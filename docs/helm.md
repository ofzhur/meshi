<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# The Helm chart

`charts/meshi`, published as `oci://ghcr.io/ofzhur/charts/meshi`, is
how meshi is installed; clusterctl's components are rendered from it
too. This page says what the chart makes, how its CRDs, tokens,
sign-in settings and accounts behave across upgrades, and how to use it
with GitOps. [Installation](install.md) is the how-to; [the chart's
README](../charts/meshi/README.md) describes every value, and
[Values](#values) below says where each is explained.

## What it renders

| Object | Name (release `meshi`) | When |
|---|---|---|
| CustomResourceDefinition | `meshiaccounts.infrastructure.cluster.x-k8s.io`, `meshihosts.infrastructure.cluster.x-k8s.io`, `meshihostdisks.infrastructure.cluster.x-k8s.io`, `meshiosprofiles.infrastructure.cluster.x-k8s.io`, for clusters `meshiclusters.infrastructure.cluster.x-k8s.io`, `meshimachines.infrastructure.cluster.x-k8s.io`, `meshimachinetemplates.infrastructure.cluster.x-k8s.io`, and of sign-in `meshiusers.auth.meshi.zhurko.de`, `meshirolebindings.auth.meshi.zhurko.de`, `meshisessions.auth.meshi.zhurko.de` | `crds.install` (default) |
| ServiceAccount | `meshi` | `serviceAccount.create` (default); with `create: false`, `serviceAccount.name` names yours |
| ClusterRole and ClusterRoleBinding | `meshi-manager` | `rbac.create`, without `watchNamespaces` (or `rbac.scope: cluster`) |
| Role and RoleBinding in each watched namespace | `meshi-manager` | `rbac.create` with `watchNamespaces` (or `rbac.scope: namespaced`) |
| Role and RoleBinding in each of `clusters.namespaces` | `meshi-clusters` | `rbac.create` with `clusters.namespaces`, where the rights are Roles; else the ClusterRole has these rules |
| Role and RoleBinding in the release's namespace | `meshi-leader-election` | `rbac.create` |
| Secret | `meshi-api-tokens` | with [shared tokens](#the-api-tokens) and without `api.auth.existingSecret`; not in a new release |
| ConfigMap | `meshi-auth` (key `auth.yaml`) | when [people sign in](#how-people-sign-in), as in a new release, or with `api.auth.publicURL` |
| Role and RoleBinding in the release's namespace | `meshi-auth` | `rbac.create`, with that ConfigMap or `api.auth.existingConfigMap` |
| ClusterRole | `meshi-auth-admin`, `meshi-auth-viewer`, `meshi-auth-binding-editor` | as the Role `meshi-auth` |
| Deployment | `meshi` | always |
| Service | `meshi` (port `http` 80, `metrics` 8082 when asked for) | always |
| Ingress | `meshi` | `ingress.enabled` |
| ServiceMonitor | `meshi` | `metrics.serviceMonitor.enabled` and the cluster serves `monitoring.coreos.com/v1` (or `force`) |
| PodDisruptionBudget | `meshi` | `podDisruptionBudget.enabled` |
| NetworkPolicy | `meshi` | `networkPolicy.enabled` |
| MeshiAccount | as in `accounts` | `accounts` given and the cluster serves the CRDs |
| Namespace | the release's | `createNamespace` (static manifests only) |
| Pod (`helm test`) | `meshi-test-healthz` | `helm test` |

Every object has the labels `app.kubernetes.io/name`, `instance`,
`version`, `managed-by`, `part-of: meshi`, `helm.sh/chart` and
`cluster.x-k8s.io/provider: infrastructure-meshi` (clusterctl's label of
a provider's objects), plus `commonLabels`. meshi's pods are selected by
`app.kubernetes.io/name`, `instance` and `component: manager`.

## The Deployment

One container, `manager`, from `ghcr.io/ofzhur/meshi` (the chart's
appVersion unless `image.tag` or `image.digest` say otherwise), with the
flags of [the design](design.md#flags-meshi):

```
--api-bind-address=:8080             the API and the UI (port http)
--health-probe-bind-address=:8081    /healthz (liveness), /readyz (readiness) (port health)
--metrics-bind-address=:8082         Prometheus metrics (port metrics; 0 with metrics.enabled false)
--leader-elect
--leader-election-namespace=$(POD_NAMESPACE)
--default-namespace=...              defaultNamespace, else the first watched namespace, else default
--watch-namespaces=a,b               watchNamespaces, when set
--multi-namespace                    multiNamespace, when true
--cluster-namespaces=a,b             clusters.namespaces, when set: whose clusters may take servers
--default-sync-interval=15m          defaultSyncInterval
--max-concurrent-operations=4        maxConcurrentOperations: host operation steps that run at once
--max-automatic-operations-per-account=2  maxAutomaticOperationsPerAccount: hosts of an account meshi
                                     acquires by itself at once
--acquisition-for-new-accounts=true  acquisition.enabledForNewAccounts: accounts added in the UI or through
                                     the API have their hosts acquired unless they say otherwise, and
                                     with an SSH key their servers wait in the rescue system
--ump-storage=https://...            ump.storage, when set: where the published OS profiles are read
--ump-rescue-version=...             ump.rescueVersion, when set: the version of ump's rescue image an
                                     install loads
--auth-mode=token                    api.auth.mode
--tokens-dir=/etc/meshi/tokens       the tokens Secret, mounted read-only (with shared tokens)
--tokens-dir=                        no shared tokens, as in a new release
--allowed-hosts=meshi,...            the Service's names, localhost, 127.0.0.1, ::1, the Ingress hosts,
                                     publicURL's host and api.allowedHosts
--trusted-proxies=a,b                api.trustedProxies, when set
--proxy-user-header=X-Forwarded-Email  api.auth.proxyUserHeader, when set (auth mode none)
--auth-config=/etc/meshi/auth/auth.yaml  when people sign in: a new release, api.auth.publicURL or
                                     api.auth.existingConfigMap
--system-namespace=$(POD_NAMESPACE)  with --auth-config: where users, bindings, sessions and sign-in Secrets live
--node-addresses=$(NODE_IP)          with api.auth.terminal.enabled or api.auth.existingConfigMap: the address of
                                     the pod's node, where a terminal takes more
```

and `extraArgs` after them. [Flags](reference.md#flags) explains
each. Kubernetes asks the port `health`; a load balancer that asks the
pods itself asks `/readyz` on the port `http` ([health
checks](reference.md#health-checks)). The pod runs as user and group 65532,
non-root, with a read-only root file system (and an `emptyDir` on
`/tmp`), no capabilities, no privilege escalation and the
`RuntimeDefault` seccomp profile: the Pod Security Standard
`restricted`. The pod template carries a checksum of the tokens Secret
the chart renders (`checksum/tokens`) and of its `auth.yaml`
(`checksum/auth`), so an upgrade that changes either restarts meshi
(meshi also reads the token files and `auth.yaml` again by itself when
they change).

## CRDs

Helm installs CRDs from a chart's `crds/` directory once and never
upgrades or deletes them. meshi's CRDs change with meshi, so the chart
renders them as ordinary templates instead, from `files/crds/` (copied
from `config/crd/bases` by `make generate`; CI checks the two agree):

- `helm upgrade` applies the new CRDs with the new meshi;
- `helm.sh/resource-policy: keep` (`crds.keep`, default on) keeps them
  when the release is uninstalled, and with them every account, host and
  OS profile (deleting a CRD deletes all its objects);
- a later `helm install` of the same release name and namespace takes
  the kept CRDs over again;
- `crds.install: false` leaves them to you, for clusters where CRDs are
  managed apart: apply `files/crds/*.yaml` of the chart's version before
  installing or upgrading it. With older CRDs, meshi runs, but its API
  refuses what they do not know, such as a host's own price and date;
  without the CRD of a kind it needs, `MeshiHostDisks` for example, it
  does not stay up ([upgrade](install.md#crds-and-new-fields)).
- `helm rollback` puts the earlier release's CRDs back
  ([upgrade](install.md#upgrade) says what that drops).

## How people sign in

`api.auth.signIn` says it:

| Value | People | Shared tokens |
|---|---|---|
| `two-factor` | local users with a password and a code from an authenticator app; meshi makes the first administrator, `admin`, with a one-time password | off, unless `api.auth.tokens.enabled: true` |
| `password` | the same without the code, and with passwords of at least 15 characters | the same |
| `token` | nobody, unless `api.auth.publicURL` with providers or local users says so | on, unless `api.auth.tokens.enabled: false` |
| empty (default) | `two-factor` for a new release; a release that is there stays as it is | |

**Scripts that install the chart and work with the shared token** set
one value: `api.auth.tokens.enabled: true` for a token beside the people,
or `api.auth.signIn: token` for the shared tokens alone.

**A new release** is one with nothing before it: Helm installs it, and the
release's namespace has no tokens Secret and no `auth.yaml` of this name,
no `MeshiUser`, and no `MeshiRoleBinding` that gives `user-admin`, which
`helm uninstall` keeps. The chart asks the cluster for that.

**An upgrade changes nothing by itself.** The chart writes its choice, or
yours, into the annotation `auth.meshi.zhurko.de/sign-in` of the
Deployment, and the next upgrade reads it there. The ConfigMap `meshi-auth`
has it too, for an upgrade that finds no Deployment: in a new release from
the start, in one that goes over to people from the upgrade after that. A
Deployment without the annotation is from before
this value, or its values say themselves how people sign in: its shared
tokens, local users, providers or `auth.yaml` stay as they are. It is the
same after `helm rollback`, after an upgrade that failed half way, and with
`--reuse-values`. To go from one to the other, write the value down once; it
holds from then on, also when it leaves the values again:

```console
$ helm upgrade meshi oci://ghcr.io/ofzhur/charts/meshi -n meshi-system \
    --reuse-values --set api.auth.signIn=two-factor
```

A release that goes from the tokens to people keeps the tokens it has, for
scripts, until `api.auth.tokens.enabled` is `false`. Where Helm does not see
the cluster (Argo CD, `helm template`), it keeps those of
`api.auth.existingSecret` only.

**Where an empty value keeps the shared token.** A new release must have a
way in, and must not stand open. So it has the shared tokens, and its notes
say `No second factor`, why, and what to set, when:

| | Why | What to do |
|---|---|---|
| Helm does not see the cluster: `helm template`, a client's dry run, Argo CD | The chart cannot know whether the release is new. | Write `api.auth.signIn` down ([GitOps](#gitops)). |
| `MeshiUsers` of an earlier release are there | They sign in as before, and nobody gets a new one-time password. The chart cannot know whether you still can. | `api.auth.signIn: two-factor` when you can ([installing again](install.md#installing-again)). |
| A `MeshiRoleBinding` that gives `user-admin` is there, and no user | meshi makes no first administrator beside it. | Delete it, or name the identity provider of its people; then `api.auth.signIn: two-factor` ([installing again](install.md#installing-again)). |
| An install failed before it made anything | An upgrade follows it, and nothing says how the release was meant. | Write `api.auth.signIn` down. |
| An Ingress without TLS for its first host, or with a wildcard there | Passwords go over `https` only, and people need an address. | Name the host in `ingress.tls`, or set `api.auth.publicURL`. |
| `service.type` is not `ClusterIP` | The network would reach meshi over plain `http`. | HTTPS in front, and `api.auth.publicURL`. |
| `api.allowedHosts` | People open an address that the chart does not know. | `api.auth.publicURL` |
| Accounts in the release's own namespace | It holds the users and their Secrets. | `defaultNamespace`, or the accounts' `namespace` |
| `api.auth.existingSecret` | You brought tokens. | `api.auth.signIn: two-factor`; the tokens go on working. |
| `rbac.create: false`; `watchNamespaces` with `crds.install: false`; `crds.install: false` in a cluster without the CRDs | meshi would lack rights or kinds, or the chart would make ClusterRoles that you did not ask for. | Grant or apply them, then `api.auth.signIn: two-factor`. |
| `extraArgs` with `--auth-mode`, `--auth-config`, `--tokens-dir`, `--system-namespace` or `--allowed-hosts` | They say how people sign in, or where. | Take them out. |

Values that say it themselves, `api.auth.identityProviders`,
`api.auth.local.enabled`, `api.auth.roleBindings` and
`api.auth.existingConfigMap`, mean in a new release what they always did:
the ways they name, and the shared tokens beside them until
`api.auth.tokens.enabled` is `false`.

**With `two-factor` or `password` and a role binding in the values that
gives `user-admin`**, meshi makes no first administrator: the binding says
who manages the users. It has to name people of an identity provider, or
local users who are there already.

**The address** where people sign in is `api.auth.publicURL`. Without it the
chart takes `https://` and the Ingress' first host when `ingress.tls` names
that host (or `*.example.com` for `meshi.example.com`), else
`http://localhost:8080`, for a port-forward. A session belongs to its
address: with an Ingress people open the Ingress, and not a port-forward.

**A look at an upgrade.** `helm upgrade --dry-run=server` asks the cluster
and shows what the upgrade would do. `--dry-run=client` and `helm template`
do not, and show the shared tokens unless the values name
`api.auth.signIn`.

**The installer's rights.** The chart reads the release's Deployment, its
tokens Secret, and its ConfigMap where people sign in. For a new release it
also reads the ClusterRole `cluster-admin` (or, where there is none, the
Namespace `kube-system`), to know that it sees the cluster, the CRDs of
`meshiusers` and `meshirolebindings`, and lists both in the release's
namespace. Helm ends with an error when Kubernetes forbids one of them; with
`api.auth.signIn` set the chart asks for the release's own objects only.
People's sign-in brings [ClusterRoles](#rights): whoever may not make those
sets `api.auth.signIn: token`.

## The API tokens

With shared tokens, meshi reads the files `admin` and `viewer` from
`/etc/meshi/tokens`: the keys of the tokens Secret. A new release has
none ([How people sign in](#how-people-sign-in));
`api.auth.tokens.enabled: true` gives it some, for scripts. The first
time the chart makes `<fullname>-api-tokens` with 48 random
characters per role. On every upgrade it looks the Secret up and keeps
it exactly as it is: a token you rotated with `kubectl patch`, a role
you turned off by emptying its key or by removing the key (an upgrade
makes no new token for it). Deleting the Secret and upgrading makes
new tokens. In a release for people `api.auth.tokens.enabled: false` takes
the Secret away with the next upgrade.

The lookup needs the cluster. Where the chart is rendered without one
(`helm template`, Argo CD, `helm install --dry-run`), the chart would
make new tokens on every render; there, create the Secret yourself and
name it:

```console
$ kubectl -n meshi-system create secret generic meshi-tokens \
    --from-literal=admin="$(openssl rand -hex 32)" \
    --from-literal=viewer="$(openssl rand -hex 32)"
```

```yaml
api:
  auth:
    existingSecret: meshi-tokens
```

A Secret of your own is mounted as optional: until it exists, meshi
runs and refuses every API request. An external secrets operator or
sealed secrets can provide it.

With `api.auth.mode: none` there is no Secret and no mount; see
[installation](install.md#behind-an-authenticating-proxy) before using
it. The chart refuses to render that mode unless `networkPolicy.enabled`
is set and `networkPolicy.apiFrom` names who may reach the API port
(your authenticating proxy), or `api.auth.allowUnrestrictedNone: true`
says that something else limits who reaches meshi. Its notes then tell
you to open the UI through the proxy, not through a port-forward,
which would skip it. `api.auth.proxyUserHeader` names the header in
which the proxy names the person, for the audit log; it needs
`api.trustedProxies` and gives no role.

## Sign-in

A new release has sign-in sessions and local users
([How people sign in](#how-people-sign-in)). `api.auth.publicURL` turns
them on by itself too, with identity providers
(`api.auth.identityProviders`) and local users (`api.auth.local`) as the
values name them. With shared tokens alone the chart renders no
`auth.yaml`, no ConfigMap and no sign-in Role.
[Authentication](authentication.md) is the how-to;
this section says what the chart does with those values.

- **`auth.yaml`.** The chart renders the values under `api.auth` into
  the ConfigMap `meshi-auth`, key `auth.yaml` (kind `AuthConfig`,
  [reference](reference.md#authyaml)), mounted read-only at
  `/etc/meshi/auth/auth.yaml` and passed as `--auth-config`.
  `api.allowedHosts` and `api.trustedProxies` go to the flags, not to
  the file. meshi reads the file every 10 seconds; an upgrade that
  changes it also rolls the pods (`checksum/auth`).
- **Client secrets are not values.** Each provider names a Secret in
  the release's namespace (`clientSecretRef: {name, key}`); the notes
  print the `kubectl create secret` command for each.
- **Private CAs.** A provider's `caConfigMap: {name, key}` is mounted at
  `/etc/meshi/auth-ca/<id>/ca.crt` and becomes the provider's `caFile`.
  The volume is optional: until the ConfigMap exists, that provider is
  not ready and the rest works.
- **Your own `auth.yaml`.** `api.auth.existingConfigMap` names a
  ConfigMap in the release's namespace, with the key `auth.yaml`, that
  you write ([auth.yaml without the chart's
  values](authentication.md#authyaml-without-the-charts-values)). It is
  mounted as optional: meshi runs with shared tokens only until it
  exists, and the kubelet fills the volume within a minute or two after
  you create or change it, without a restart. The chart renders the
  sign-in Role for it. `publicURL`, `identityProviders`, `roleBindings`
  and `local.enabled` then belong in that file; the chart refuses them
  as values.
- **Rights.** The Role `meshi-auth` lets meshi keep its users, role
  bindings, sessions and sign-in Secrets in the release's namespace
  ([Rights](#rights)). The three ClusterRoles are for people who manage
  access with kubectl; the chart binds none of them.
- **The CRDs** of sign-in come with the others (`crds.install`).

The chart refuses to render, with a message that says what to change:

- `api.auth.publicURL` that is not `https://` (plain `http://` only on
  `localhost`, `127.0.0.1` or `[::1]`), or that has a path, a query, a
  fragment or a user name;
- `api.auth.publicURL` with `api.auth.mode: none`;
- `api.auth.signIn: two-factor` or `password` with `api.auth.mode: none` or
  with `api.auth.existingConfigMap`, whose file says it then;
- `api.auth.local.mfa.required: false` with `two-factor`, also where the
  release has it without the value: `api.auth.signIn: password` is the way
  without a code;
- `api.auth.identityProviders`, `api.auth.local.enabled` or
  `api.auth.roleBindings` without `api.auth.publicURL`;
- `api.auth.local.bootstrap.username` without
  `api.auth.local.enabled`;
- `api.auth.tokens.enabled: false` where nobody could sign in: without
  `signIn` for people, and without `publicURL` and a provider or local
  users;
- where people sign in, an account in the release's namespace,
  from `accounts` or through `defaultNamespace` and `watchNamespaces`:
  that namespace holds meshi's users, sessions and sign-in Secrets;
- `api.auth.existingConfigMap` together with `publicURL`,
  `identityProviders`, `roleBindings` or `local.enabled`;
- `api.auth.terminal.enabled` where nobody signs in as a person: without
  `api.auth.publicURL`, or with `api.auth.existingConfigMap`, whose file
  says it then;
- `api.auth.proxyUserHeader` in auth mode `token`, with
  `api.auth.allowUnrestrictedNone`, or without `api.trustedProxies`;
- two providers with the same `id`, a provider with no preset or more
  than one, and a provider that would let anyone with an account at it
  sign in: Google without `domains`, GitHub without `organizations`,
  Entra ID with a tenant that is not one organization's, gitlab.com
  without `groups`, Okta, Keycloak and generic OIDC without
  `allowedGroups` (or `allowedEmailDomains` for OIDC) or
  `restrictedByProvider: true`;
- a role binding whose subject names a provider that is not in
  `api.auth.identityProviders`.

The notes Helm prints after an install or upgrade where people sign in say
the address, list the redirect URIs to register
(`<publicURL>/auth/callback/<id>`) and the Secrets to create, show how
to read the first administrator's one-time password and to forward the
port, and warn about:

- settings weaker than their floor ([Settings below their
  floor](authentication.md#settings-below-their-floor));
- providers without `maxAuthAge`, which may sign people in again from
  their own session when meshi's ends;
- an Ingress without `api.trustedProxies`;
- a wildcard Ingress host, which `--allowed-hosts` cannot hold;
- terminals on hosts, and the providers whose people get none and can
  change nobody's access while they are on;
- `networkPolicy.egress` with identity providers, which meshi must
  reach on port 443.

After every upgrade they also repeat that meshi answers only the names
of `--allowed-hosts` (`421` for others) and that shared tokens shorter
than 32 characters no longer work.

## Rights

The manager rules, in the ClusterRole or in each watched namespace's
Role:

| API group | Resources | Verbs |
|---|---|---|
| `infrastructure.cluster.x-k8s.io` | `meshiaccounts`, `meshihosts`, `meshihostdisks`, `meshiosprofiles` | get, list, watch, create, update, patch, delete |
| `infrastructure.cluster.x-k8s.io` | `meshiaccounts/status`, `meshihosts/status`, `meshihostdisks/status`, `meshiosprofiles/status` | get, update, patch |
| `infrastructure.cluster.x-k8s.io` | `meshiaccounts/finalizers`, `meshihosts/finalizers` | update |
| `""` | `secrets` | get, create, update, patch, delete |
| `""`, `events.k8s.io` | `events` | create, patch |

plus `rbac.extraRules`. With `rbac.create: false` you grant them
yourself, those a new release adds before you upgrade to it
([upgrade](install.md#crds-and-new-fields)). meshi reads the Secrets accounts name by name,
past its cache, and never lists or watches Secrets. In the release's
namespace, `meshi-leader-election` grants the Lease (`coordination.k8s.io`
`leases`: get, list, watch, create, update, patch, delete) and events.
The bindings name the chart's ServiceAccount, or `serviceAccount.name`
with `serviceAccount.create: false`; without a name the chart refuses
to render rather than bind meshi's rights to the namespace's `default`
ServiceAccount.

With `clusters.namespaces`, meshi looks after [the clusters
there](cluster-api.md#7-clusters-on-your-servers) and needs, in the
ClusterRole or, with `watchNamespaces`, in the Role `meshi-clusters` in each
of those namespaces, which must exist when the chart is installed or upgraded:

| API group | Resources | Verbs |
|---|---|---|
| `cluster.x-k8s.io` | `clusters`, `machines` | get, list, watch |
| `cluster.x-k8s.io` | `machinedeployments`, `machinesets` | get |
| `controlplane.cluster.x-k8s.io` | `taloscontrolplanes` | get |
| `infrastructure.cluster.x-k8s.io` | `meshiclusters`, `meshimachines`, `meshimachinetemplates` | get, list, watch, update, patch |
| `infrastructure.cluster.x-k8s.io` | `meshiclusters/status`, `meshimachines/status` | get, update, patch |
| `infrastructure.cluster.x-k8s.io` | `meshiclusters/finalizers`, `meshimachines/finalizers`, `meshimachinetemplates/finalizers` | update |
| `""` | `namespaces`, `secrets` | get |

Where a Role is missing, or went with its namespace, meshi says once in its
log which namespace it may not read, and looks after the others. Take a
namespace off the list before you delete it: the next `helm upgrade` cannot
put a Role into one that is gone. And before both, [delete its
`Cluster`s](cluster-api.md#list-a-namespace) and wait until they are gone: Kubernetes
deletes the Role while the machines are still there, and then the namespace [stays
`Terminating`](troubleshooting.md#a-namespace-with-clusters-stays-terminating).

meshi reads there the Secrets that `Machine`s name, by name. It reads `machinedeployments`,
`machinesets` and `taloscontrolplanes` by name too, and only before it gives a server back:
whether what owns the `Machine` [is still there](cluster-api.md#when-a-machine-goes). The
namespace itself it reads for the same: whether somebody is deleting all of it. In a Role that
right reaches this one namespace, in the ClusterRole every one. meshi gets no
right to make or delete anything there, and none in the clusters that
Cluster API makes. The chart refuses a namespace of the inventory in this
list (`defaultNamespace`, `watchNamespaces`).

When meshi can turn sign-in sessions on (a new release,
`api.auth.publicURL` or `api.auth.existingConfigMap`), the Role
`meshi-auth` in the release's namespace adds:

| API group | Resources | Verbs |
|---|---|---|
| `auth.meshi.zhurko.de` | `meshiusers`, `meshirolebindings`, `meshisessions` | get, list, watch, create, update, patch, delete |
| `auth.meshi.zhurko.de` | `meshiusers/status`, `meshisessions/status` | get, update, patch |
| `auth.meshi.zhurko.de` | `meshiusers/finalizers` | update |
| `""` | `secrets` | get, create, update, patch, delete |

The Secrets are the keyring, local users' credentials, the bootstrap
and reset passwords, and the providers' client secrets; meshi reads
them by name and never lists them. The ClusterRoles for people, to bind
in the release's namespace with RoleBindings of your own:

| ClusterRole | Gives |
|---|---|
| `meshi-auth-admin` | every verb on users, role bindings and sessions; get and delete on the Secrets `meshi-auth-keyring` and `meshi-auth-bootstrap` |
| `meshi-auth-viewer` | get, list, watch on users and role bindings |
| `meshi-auth-binding-editor` | every verb on role bindings |

Kubernetes does not check what meshi's API checks (that nobody grants
more than they hold), so `meshi-auth-binding-editor` and
`meshi-auth-admin` amount to full control of meshi's access. Reading a
reset's temporary password (`meshi-auth-resets-<uid>`) needs get on
every Secret of the namespace, which neither gives
([Rights in meshi's namespace](security.md#rights-in-meshis-namespace)).
[Security](security.md#kubernetes-rbac) explains what each right is for
and what rights on meshi's objects mean for your servers.

## Accounts from values

For GitOps, accounts can be values. Each names a credentials Secret that
already exists in its namespace (`login` and `password` for
`hetzner-robot`, `token` for `hetzner-cloud`, see
[ISP accounts](accounts.md)):

```yaml
accounts:
  - name: robot-main            # at most 40 characters; host names append the server number
    namespace: infra            # default: the default namespace
    type: hetzner-robot
    existingSecret: robot-main-credentials
    description: Dedicated servers of the platform team
    syncInterval: 30m
    paused: false               # true: no syncs, no operations
    hostLabels:
      env: prod
    inspection:                 # optional SSH hardware inspection: a key, a password or both
      existingSecret: robot-main-ssh   # key ssh-privatekey
      existingPasswordSecret: robot-main-root-password   # key password
      passwordToNewHostKey: false      # the password only to a recorded host key
      user: root
      port: 22
      auto: false
      registerKey: true         # keep the public key at the ISP; default: false
    acquisition:                # optional: look at each server before its host is Available
      enabled: true
      rescue:                   # optional
        required: false         # true: Available only while the server waits in the rescue system
        trustFirstHostKey: false   # hetzner-cloud: true lets meshi use its rescue system
    keep: false
```

Things to know:

- **Inspection takes a key, a password or both.** `existingSecret` names
  the key Secret, `existingPasswordSecret` the password Secret; the
  chart refuses an `inspection` with neither. With both, meshi tries the
  key first. A password goes only to a server whose host key meshi has
  recorded, unless `passwordToNewHostKey: true`, which hands it to
  whoever answers first; a key recorded by a first login with the key is
  only as good as that login ([SSH
  inspection](accounts.md#a-password-instead-of-a-key-or-as-well)).
  meshi refuses a password Secret that an account names as its
  credentials.
- **The key is a Secret of your own.** meshi makes no key for an
  account from values: Helm cannot make a key that stays the same
  across upgrades, and a new one at each upgrade would lock meshi out
  of the servers. Create the key Secret yourself
  ([SSH inspection](accounts.md#1-generate-a-key)). meshi shows its
  public half and fingerprints in the account's `status.ssh` and on its
  card. **New key…** in the UI answers `409` for a key Secret of your
  own named `<name>-ssh` (as `robot-main-ssh` above); for any other name
  it points `sshKeyRef` at `<name>-ssh`, and the next upgrade points it
  back. Change the key in your Secret instead.
- **Acquisition is off unless an account says so.**
  `acquisition.enabledForNewAccounts` is for accounts added in the UI or
  through the API only; an account from values has its hosts acquired
  only with its own `acquisition: {enabled: true}`
  ([acquisition](accounts.md#acquisition)). To the servers the account
  has then, meshi logs in only when somebody asks for it.
- **`acquisition.rescue.required: true`** has the account's hosts be
  `Available` only while their servers [wait in the rescue
  system](accounts.md#servers-that-wait-in-the-rescue-system). It needs
  `acquisition.enabled: true`, without which Kubernetes refuses the
  account, and a key Secret. The upgrade that sets it restarts no server:
  the hosts whose servers do not wait there become `Pending` until somebody
  moves them. From then on meshi [moves a server
  back](hosts.md#when-a-server-that-waits-restarts) that restarts while it waits
  there. An account from values never has this by itself, though a new one from
  the UI or the API does. Without the value the UI asks once what the account
  is to do; write `false` to answer it. The chart writes a `false` like a `true`, as
  for `registerKey` below.
- **`acquisition.rescue.newServers: true`** has meshi restart the account's [new
  servers](accounts.md#new-servers-by-themselves) into the rescue system by itself: those
  that come later, take the account's key and hold nothing but a fresh system, which may be
  erased then. It needs `required: true`, without which Kubernetes refuses the account; a
  `required: false` in the values turns it off with it.
  An account from values never has it unless it says so. The servers that the account has
  as an upgrade sets it are not new, and none of them restarts.
- **`acquisition.rescue.trustFirstHostKey: true`** is what an account of
  type `hetzner-cloud` needs to use the rescue system: for [acquiring a host
  through it](hosts.md#acquiring-through-the-rescue-system), leaving one
  there and installing. No password goes anywhere because of it.
  `inspection.passwordToNewHostKey: true` allows the same, and more.
- **The key is registered at the ISP only when an account says so.** With
  `inspection.registerKey: true`, each sync registers the public half of
  the key when it is not there, so that you can choose it when you order
  a server; without it a sync of an account from values changes nothing
  at the ISP ([the key at the ISP](accounts.md#the-key-at-the-isp)). The
  UI's button turns it on in the object, and an upgrade leaves that as it
  is while the values do not name `registerKey`. Turn it off in the UI
  again, or write `registerKey: false` into the values. With Helm 3 the
  next upgrade then turns it off. With Helm 4, for a release that it
  installed itself, that upgrade ends with a conflict that names the
  field, until you give it `--force-conflicts`. Where the values already
  said `registerKey: false` before somebody pressed the button, a
  client-side upgrade (Helm 3's way) leaves it on, because it writes only
  what changed in the values: turn it off in the UI then.
- **They come with the second render.** Helm checks every object of a
  release against the cluster's APIs before it creates any, so it
  cannot create a `MeshiAccount` in the release that installs the
  `MeshiAccount` CRD. The chart therefore renders the accounts only when
  the cluster serves the CRDs: a first install that brings the CRDs
  creates no accounts (the notes say so), the next `helm upgrade`
  creates them. Argo CD renders again by itself; with Flux, or to have
  them at once, keep accounts as plain manifests applied after the
  release (a Flux Kustomization that `dependsOn` the HelmRelease).
- **Removing an account from the values deletes it, and its hosts with
  it** (with their labels, descriptions, maintenance flags and holds;
  the servers at the ISP are not touched, and a new account lists them
  again). Its archived hosts stay: they have no owner, and a new account
  of the same name leaves them archived. `keep: true` leaves the account
  in place when it leaves the values or the release is uninstalled.
- **An account from values is Helm's**: change it in the values, not with
  the UI. `passwordToNewHostKey` is as `registerKey` above: the chart
  writes a `false` too, and what the values do not name stays as the UI
  has it. So a `false` in the values turns off what somebody turned on in
  the UI. With Helm 3, and with Helm 4 for a release that Helm 3
  installed, it does so when that `false` is new, without a word. With
  Helm 4, for a release that it installed itself, the upgrade ends with a
  conflict that names the field, until you give it `--force-conflicts`.
- **An upgrade does not resume an account that somebody paused in the
  UI**, also where the values say `paused: false`: the operations that
  wait for that would start. Resume it in the UI or with kubectl. A
  `paused: true` in the values pauses the account, and it goes on when the
  values stop saying so.
- With `watchNamespaces`, every account's namespace must be one of them.

## Metrics

meshi serves Prometheus metrics (controller-runtime's: reconciles,
work queues, Go runtime; and meshi's own, `meshi_*`, listed in
[Metrics](reference.md#metrics)) on port 8082 unless `metrics.enabled`
is false.
`metrics.service.enabled` adds the port to the Service;
`metrics.serviceMonitor.enabled` makes a ServiceMonitor (and adds the
port) when the cluster serves the Prometheus Operator's API, which
`helm template` cannot know: there, set `metrics.serviceMonitor.force`.

## Network policy

With `networkPolicy.enabled`, a NetworkPolicy lets in:

- port 8080 (the API and the UI) from `networkPolicy.apiFrom`, or from
  anywhere when it is empty;
- port 8081 (the probes) from anywhere;
- port 8082 (metrics) from `networkPolicy.metricsFrom`, or from
  anywhere when it is empty.

`networkPolicy.egress.enabled` restricts meshi's own connections to DNS,
the Kubernetes API (`apiServerPorts` to `apiServerTo`), HTTPS, SSH
(`sshPorts`) and port 50000 to `egress.to`, and `extraRules`. Port 50000 is
that of [Talos](hosts.md#talos): an install of it ends once the server shows a
certificate of its cluster there. The default `to` is any
address but the link-local range (cloud metadata services); narrow it to
your servers' networks and the ISP APIs' addresses, and set
`apiServerTo` to the API server's addresses, as
[security](security.md#the-url-setting-and-outbound-requests) advises.
NetworkPolicies match addresses, not host names. `sshPorts` has 22 only:
add the port of an account's SSH settings, or of [a server's own
login](hosts.md#a-server-with-a-login-of-its-own), when it is another one.
With identity providers, meshi must reach each one on port 443: keep their addresses
inside `egress.to`, or add them in `egress.extraRules`, or the provider
stays not ready. The storage of the published OS profiles
(`ump.zhurko.de`, or yours in `ump.storage`) is reached the same way; a
storage over plain `http` or on another port than 443 needs a rule in
`egress.extraRules`. Where meshi cannot reach it, the list of published
profiles shows the error and all else works
([OS profiles](profiles.md#the-storage)).

## GitOps

**Argo CD**, the chart from the OCI registry (register
`ghcr.io/ofzhur/charts` as a Helm repository with OCI enabled first):

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Application
metadata:
  name: meshi
  namespace: argocd
spec:
  project: default
  source:
    repoURL: ghcr.io/ofzhur/charts
    chart: meshi
    targetRevision: 0.1.0
    helm:
      valuesObject:
        api:
          auth:
            signIn: two-factor              # Argo CD renders without the cluster: say it
            publicURL: https://meshi.example.com
  destination:
    server: https://kubernetes.default.svc
    namespace: meshi-system
  syncPolicy:
    automated: {}
    syncOptions:
      - CreateNamespace=true
```

meshi makes the first administrator and the one-time password itself, so
nothing secret is in the application: read the password with `kubectl`
([Sign in](install.md#sign-in)). Leave `publicURL` out to sign in through a
port-forward. For shared tokens, create the Secret and name it in
`existingSecret`, with `signIn` or without. An application that is there
already and has no `signIn` keeps what it has. Before Argo CD, or
`helm template`, takes over a release that Helm installed, write `signIn`
down: without it the chart renders the shared tokens there, and people can
no longer sign in.

**Flux**, a HelmRelease from an OCIRepository:

```yaml
apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: meshi
  namespace: meshi-system
spec:
  interval: 1h
  url: oci://ghcr.io/ofzhur/charts/meshi
  ref:
    tag: 0.1.0
  layerSelector:
    mediaType: application/vnd.cncf.helm.chart.content.v1.tar+gzip
    operation: copy
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: meshi
  namespace: meshi-system
spec:
  interval: 1h
  chartRef:
    kind: OCIRepository
    name: meshi
  values:
    api:
      auth:
        signIn: two-factor
```

Flux installs with Helm itself, so the chart sees the cluster: tokens are
kept, and a new release without `signIn` has `two-factor` too. Write it
down all the same. When an install fails late, after meshi made its first
administrator, and Flux removes it and tries again (`install.remediation`),
the chart finds that user and keeps to the shared token unless the values
say otherwise. `helm install --rollback-on-failure` (`--atomic` with Helm 3)
is the same.

## Static manifests

`helm template` renders the chart for tools that apply YAML. Pass the
Kubernetes version (Helm 3 assumes 1.20, which the chart's `kubeVersion`
refuses) and, as for Argo CD, how people sign in:

```console
$ helm template meshi oci://ghcr.io/ofzhur/charts/meshi --version 0.1.0 \
    --namespace meshi-system --kube-version 1.34.0 --skip-tests \
    --set api.auth.signIn=two-factor > meshi.yaml
```

For shared tokens, `--set api.auth.existingSecret=meshi-tokens` with a
Secret of your own. Without either, each render makes new tokens, and they
are in the file.

Each release's `infrastructure-components.yaml` for clusterctl is made
this way by `hack/release-manifests.sh` (`make release-manifests`):
with the namespace object (`createNamespace`), with the optional
ConfigMap `meshi-auth` for sign-in (`api.auth.existingConfigMap=meshi-auth`,
so the Role `meshi-auth` is there too) and the optional Secret
`meshi-api-tokens` for shared tokens
(`api.auth.existingSecret=meshi-api-tokens`), which whoever installs it
creates, without the test. Its one variable for clusterctl,
`MESHI_CLUSTER_NAMESPACES`, stands for `clusters.namespaces`. `VERSION`
sets the chart's version and appVersion, and so the image tag;
`IMAGE_REPOSITORY` and `IMAGE_TAG` override the image
([A build that is not released](cluster-api.md#a-build-that-is-not-released)).

## Values

[The chart's README](../charts/meshi/README.md) describes every value,
with its type and default; `make chart-docs` writes it from
`values.yaml`. This index says where each is explained.

| Values | Where |
|---|---|
| `nameOverride`, `fullnameOverride`, `commonLabels` | the objects' names and labels: [What it renders](#what-it-renders) |
| `image.repository`, `image.tag`, `image.digest`, `image.pullPolicy`, `imagePullSecrets` | [The Deployment](#the-deployment) |
| `replicaCount`, `leaderElection.enabled` | [The Deployment](#the-deployment); the API and the UI run in every replica, the sync worker and the operations in the leader only |
| `watchNamespaces`, `defaultNamespace`, `multiNamespace`, `defaultSyncInterval`, `maxConcurrentOperations`, `maxAutomaticOperationsPerAccount`, `acquisition.enabledForNewAccounts`, `extraArgs`, `extraEnv` | [The Deployment](#the-deployment) and [Flags](reference.md#flags); acquisition: [ISP accounts](accounts.md#acquisition); `multiNamespace`: [One namespace or several](install.md#one-namespace-or-several) |
| `clusters.namespaces` | `--cluster-namespaces`: [a listed namespace](cluster-api.md#list-a-namespace), and the [rights](#rights) there |
| `ump.storage`, `ump.rescueVersion` | `--ump-storage` and `--ump-rescue-version`: [The storage](profiles.md#the-storage) of the published OS profiles, and the rescue image an [install](hosts.md#installing-an-operating-system) loads from it |
| `api.auth.signIn` | [How people sign in](#how-people-sign-in) |
| `api.auth.mode`, `api.auth.existingSecret`, `api.auth.allowUnrestrictedNone`, `api.auth.proxyUserHeader`, `api.auth.tokens.enabled`, `api.auth.tokens.uiSignIn` | [The API tokens](#the-api-tokens) and [Sign-in methods](authentication.md#sign-in-methods) |
| `api.allowedHosts`, `api.trustedProxies` | `--allowed-hosts` and `--trusted-proxies`: [The Host check](security.md#the-host-check), [Turning sign-in on](authentication.md#turning-sign-in-on) |
| `api.auth.publicURL`, `api.auth.existingConfigMap` | [Sign-in](#sign-in) |
| `api.auth.sessions.idleTimeout`, `api.auth.sessions.absoluteTimeout`, `api.auth.sessions.maxPerUser`, `api.auth.sessions.keyRotationInterval`, `api.auth.sessions.codeValidFor`, `api.auth.users.inactiveAfter`, `api.auth.throttle.failuresPerAddress`, `api.auth.audit.reads` | `auth.yaml`'s fields of the same names: [auth.yaml](reference.md#authyaml) |
| `api.auth.terminal.enabled`, `api.auth.terminal.maxDuration`, `api.auth.terminal.idleTimeout` | [Terminals on hosts](install.md#terminals-on-hosts), off by default |
| `api.auth.local.enabled`, `api.auth.local.bootstrap.username`, `api.auth.local.mfa.required`, `api.auth.local.password.minLength`, `api.auth.local.password.maxLength`, `api.auth.local.password.composition`, `api.auth.local.password.history`, `api.auth.local.password.maxAge`, `api.auth.local.password.temporaryLifetime`, `api.auth.local.lockout.attempts`, `api.auth.local.lockout.duration`, `api.auth.local.hash.algorithm` | [auth.yaml](reference.md#authyaml) and [Local users](authentication.md#local-users) |
| `api.auth.identityProviders` | [Identity providers in auth.yaml](reference.md#identity-providers-in-authyaml) and [Identity providers](authentication.md#identity-providers); `caConfigMap` is the chart's: [Sign-in](#sign-in) |
| `api.auth.roleBindings` | [Role bindings](authentication.md#role-bindings) |
| `service.type`, `service.port`, `service.annotations` | the Service: [What it renders](#what-it-renders) |
| `metrics.enabled`, `metrics.service.enabled`, `metrics.serviceMonitor.enabled`, `metrics.serviceMonitor.force`, `metrics.serviceMonitor.labels`, `metrics.serviceMonitor.interval`, `metrics.serviceMonitor.scrapeTimeout`, `metrics.serviceMonitor.relabelings`, `metrics.serviceMonitor.metricRelabelings` | [Metrics](#metrics) |
| `ingress.enabled`, `ingress.className`, `ingress.annotations`, `ingress.hosts`, `ingress.tls` | [Installation](install.md); the hosts go to `--allowed-hosts` |
| `serviceAccount.create`, `serviceAccount.name`, `serviceAccount.annotations`, `rbac.create`, `rbac.scope`, `rbac.extraRules` | [Rights](#rights) |
| `crds.install`, `crds.keep` | [CRDs](#crds) |
| `accounts`, `createNamespace` | [Accounts from values](#accounts-from-values), [Static manifests](#static-manifests) |
| `resources`, `podSecurityContext`, `securityContext`, `livenessProbe`, `readinessProbe`, `terminationGracePeriodSeconds` | the container: [The Deployment](#the-deployment) |
| `podAnnotations`, `podLabels`, `priorityClassName`, `nodeSelector`, `tolerations`, `affinity`, `topologySpreadConstraints`, `extraVolumes`, `extraVolumeMounts` | the pod, passed through as Kubernetes takes them |
| `podDisruptionBudget.enabled`, `podDisruptionBudget.minAvailable`, `podDisruptionBudget.maxUnavailable` | the PodDisruptionBudget: [What it renders](#what-it-renders) |
| `networkPolicy.enabled`, `networkPolicy.apiFrom`, `networkPolicy.metricsFrom`, `networkPolicy.egress.enabled`, `networkPolicy.egress.to`, `networkPolicy.egress.apiServerTo`, `networkPolicy.egress.apiServerPorts`, `networkPolicy.egress.sshPorts`, `networkPolicy.egress.extraRules` | [Network policy](#network-policy) |
| `tests.image.repository`, `tests.image.tag`, `tests.image.pullPolicy` | the `helm test` pod |

## How the chart is checked

`make chart-check` (CI runs it with Helm 4 on every pull request, the
full checks with Helm 3 as well) lints the chart,
renders it with every value set in `charts/meshi/ci/` and validates the
result with kubeconform against Kubernetes' schemas, the
`MeshiAccount` against its CRD's schema, checks what each value set must
render, what the notes say and that values it must refuse are refused, and
that `files/crds` is `config/crd/bases`. The Go tests of `hack/authconfig`
install, upgrade, roll back and remove the chart with Helm against a
Kubernetes API server: that is where the chart's questions to the cluster
are tested. `make kind-test` builds the image,
installs the chart into a kind cluster, signs in through a port-forward
with the one-time password and an app code, runs `helm test`, upgrades,
calls the API with and without a shared token, upgrades with accounts,
uninstalls and installs again, over people and over a role binding without
them, and upgrades from the last release that had
shared tokens. `make chart-docs` writes the chart's
README from `values.yaml`. [Development](development.md) has the rest.
