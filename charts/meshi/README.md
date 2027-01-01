<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0

Generated from README.md.gotmpl and values.yaml by `make chart-docs`
(helm-docs); edit those, not README.md.
-->

# meshi Helm chart

CAPSHI, the Cluster API infrastructure provider meshi: an inventory of the servers in your ISP accounts (Hetzner Robot, Hetzner Cloud) with a REST API and a web UI to see and operate them.

![Version: 0.1.0](https://img.shields.io/badge/Version-0.1.0-informational?style=flat-square) ![Type: application](https://img.shields.io/badge/Type-application-informational?style=flat-square) ![AppVersion: 0.1.0](https://img.shields.io/badge/AppVersion-0.1.0-informational?style=flat-square)

The chart installs meshi (the controllers, the inventory API and the web
UI, one binary), its CRDs `MeshiAccount`, `MeshiHost`, `MeshiHostDisks`
and `MeshiOSProfile` and the sign-in CRDs `MeshiUser`, `MeshiRoleBinding`
and `MeshiSession`, RBAC, a Service and the settings of sign-in. With
`clusters.namespaces` the machines of Cluster API take hosts of the inventory:
[a first Talos cluster](../../docs/cluster-api.md#a-first-talos-cluster).

## Requirements

Kubernetes: `>=1.31.0-0`

## Install

```console
$ helm install meshi oci://ghcr.io/ofzhur/charts/meshi \
    --namespace meshi-system --create-namespace
```

From a checkout of the repository: `helm install meshi charts/meshi
--namespace meshi-system --create-namespace`.

Read the one-time password of the first administrator `admin`, and open the
UI:

```console
$ kubectl -n meshi-system get secret meshi-auth-bootstrap -o jsonpath='{.data.password}' | base64 -d; echo
$ kubectl -n meshi-system port-forward svc/meshi 8080:80
```

Browse to <http://localhost:8080> and sign in as `admin` with that password.
meshi asks for a password of your own and sets up an authenticator app.
[Installation](../../docs/install.md) covers upgrades, uninstalling,
exposing the UI and clusterctl.

A script that installs the chart and works with the shared token `admin`
sets one value: `api.auth.tokens.enabled: true` for a token beside the
people, or `api.auth.signIn: token` for the shared tokens alone.

## What to know

- **CRDs are templates**, not in `crds/`, so `helm upgrade` updates them.
  They are kept when the release is uninstalled (`crds.keep`): deleting
  them deletes every account, host and OS profile of your own.
  `crds.install: false` leaves them to you (`files/crds/`).
- **How people sign in** is `api.auth.signIn`. A new release has
  `two-factor`: local users with a password and a code from an authenticator
  app, the first administrator `admin` with a one-time password, and no
  shared token. `password` leaves the code out, and `token` is the shared
  tokens. With the value empty an upgrade changes nothing: a release from
  before this value keeps its tokens, its users and its providers, and a new
  one keeps what it started with (the annotation
  `auth.meshi.zhurko.de/sign-in` of the Deployment says it). An empty value
  is `token` where the chart cannot know whether the release is new (`helm
  template`, a client's dry run, Argo CD, users of an earlier release), where
  a role binding without users gives `user-admin`, as meshi makes no
  administrator beside it, and where sign-in needs more from you: an Ingress
  without TLS, `api.allowedHosts`, a Service that is not `ClusterIP`, accounts
  in the release's own namespace, `api.auth.existingSecret`. NOTES says why,
  and what to set. Where Helm runs without the cluster, write the value down.
- **The address** people open is `api.auth.publicURL`. For `two-factor` and
  `password` the chart finds it: `https://` and the Ingress' first host when
  `ingress.tls` names it, else `http://localhost:8080`, for a port-forward.
- **API tokens.** Where shared tokens are on, the chart creates
  `<fullname>-api-tokens` with a random token for the roles `admin` and
  `viewer`, and keeps it exactly as it is across upgrades: rotated tokens
  stay, and a role turned off by emptying or removing its key stays off.
  Where the chart is rendered without access to the cluster (`helm
  template`, Argo CD), it cannot look the Secret up and would make new tokens
  on every render: create the Secret yourself and name it in
  `api.auth.existingSecret`. meshi refuses tokens shorter than 32
  characters. A release that goes from the tokens to `two-factor` keeps them,
  for scripts, until `api.auth.tokens.enabled` is `false`.
- **Sign-in** with identity providers (Google, GitHub, Entra ID, GitLab,
  Okta, Keycloak, any OIDC provider) comes with `api.auth.publicURL` too.
  With people the chart renders the ConfigMap `<fullname>-auth`
  (`auth.yaml`) and the Role `<fullname>-auth` (meshi's users, role
  bindings, sessions and sign-in Secrets in its namespace), and the
  ClusterRoles `<fullname>-auth-admin`, `-viewer` and `-binding-editor` to
  give people. With shared tokens alone there is none of that. Each
  provider's client secret is a Secret you create
  (`clientSecretRef`). The chart refuses a provider anyone with an
  account there could sign in with (no allowed groups, domains or
  organizations), sign-in without `publicURL`, and accounts in the
  release's namespace, which holds the users and sessions. NOTES lists
  the redirect URIs to register and the bootstrap password's command.
  `api.auth.existingConfigMap` names a ConfigMap of your own instead.
  [Authentication](../../docs/authentication.md) covers each provider.
- **Terminals.** `api.auth.terminal.enabled: true` lets people whose role is
  `admin` open a shell on a server in meshi, with a second factor that they
  proved in the last 15 minutes (`api.auth.sessions.codeValidFor`). Off by
  default. While it is on, whoever meshi
  cannot ask for a second factor cannot change who may sign in either: read
  [Terminals on hosts](../../docs/install.md#terminals-on-hosts) first.
- **Hosts.** meshi answers only requests whose `Host` is its Service's
  names, `localhost`, the Ingress hosts, the host of `api.auth.publicURL`
  and `api.allowedHosts`; others get `421`. Behind a proxy or Ingress,
  `api.trustedProxies` names the addresses whose `X-Forwarded-For` meshi
  believes.
- **`api.auth.mode: none`** turns authentication off: every request is
  admin's. Only behind an authenticating proxy, with
  `networkPolicy.enabled` and `networkPolicy.apiFrom` letting only the
  proxy in; the chart refuses to render the mode without them, unless
  `api.auth.allowUnrestrictedNone: true` says that something else limits
  who reaches meshi. Open the UI through the proxy then, not with a
  port-forward.
- **Rights.** Without `watchNamespaces`, meshi's rights on its resources,
  Secrets and events are granted cluster-wide (a ClusterRole). With
  `watchNamespaces`, a Role in each of them instead (`rbac.scope`).
  meshi reads Secrets by name and never lists them. Leader election's
  Lease is in the release's namespace. With `clusters.namespaces`, the
  rights for clusters are in the ClusterRole, or in a Role in each of
  those namespaces. With `serviceAccount.create:
  false`, name the ServiceAccount meshi runs as in `serviceAccount.name`;
  the chart refuses to bind meshi's rights to the namespace's `default`
  one.
- **Accounts from values** (`accounts`) are for GitOps: each names a
  credentials Secret that exists, and for SSH inspection a key Secret
  (`inspection.existingSecret`), a password Secret
  (`inspection.existingPasswordSecret`) or both; a password goes to a
  server whose host key meshi has not recorded only with
  `inspection.passwordToNewHostKey: true`. To acquire hosts through the
  rescue system, to leave them there or to install them, a Hetzner Cloud
  account needs `acquisition.rescue.trustFirstHostKey: true`, by which no
  password goes anywhere, or that setting.
  `inspection.registerKey: true` has each sync register the public half
  of the key at the ISP when it is not there, so that you can choose it
  when you order a server; without the value the chart leaves the
  setting alone, which is off until somebody turns it on in the UI.
  The same holds for `inspection.passwordToNewHostKey`; a `false` goes
  into the account like a `true`. `paused: true` pauses the account; a
  `false` does not resume one that somebody paused in the UI.
  `acquisition.enabled: true`
  has each server of the account looked at before its host is
  `Available`: those that are there already when somebody asks for it,
  those that come later by meshi itself. Without it an account from
  values has none looked at, `acquisition.enabledForNewAccounts` being
  for accounts added in the UI or through the API.
  `acquisition.rescue.required: true` has a host of the account be
  `Available` only while its server waits in the ISP's rescue system, ready
  for an install. Setting it restarts no server: the hosts whose servers do
  not wait there become `Pending`, and say why, until somebody moves them.
  A server that restarts while it waits there is moved back by meshi, at most 3
  times in 24 hours. It needs `acquisition.enabled: true` and a key; without the value the
  chart leaves the setting alone. With it,
  `acquisition.rescue.newServers: true` has meshi move a new server there by
  itself: one that takes the account's key and holds nothing but a fresh
  system, which it restarts. It is off without the value, unless somebody
  turned it on in the UI. Helm cannot create objects of a CRD it installs in
  the same release, so they are rendered once the cluster serves the
  CRDs: on a first install that also installs the CRDs, run `helm
  upgrade` once more (NOTES says so). Deleting an account deletes its
  hosts but the archived ones; `keep: true` leaves it in place when it
  leaves the values.
- **`helm test`** checks that meshi answers `/healthz` through its
  Service.
- Every object is labeled `cluster.x-k8s.io/provider:
  infrastructure-meshi`, as clusterctl labels a provider's objects.

## Examples

Behind ingress-nginx with TLS from cert-manager:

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
```

A release that has people and no `api.auth.publicURL` takes
`https://meshi.example.com` as its address with these values: a new one, and
one that is there and had no Ingress so far. One with a `publicURL` of its
own stays at that address: change it. One with shared tokens keeps them.

For Argo CD, or `helm template`, where the chart cannot ask the cluster: the
way of signing in, written down. meshi makes `admin` and its one-time
password itself, so nothing secret is in the values:

```yaml
api:
  auth:
    signIn: two-factor
    publicURL: https://meshi.example.com
```

Watching two namespaces, with Roles there instead of a ClusterRole, two
replicas and a disruption budget:

```yaml
watchNamespaces: [infra, team-a]
defaultNamespace: infra
replicaCount: 2
podDisruptionBudget:
  enabled: true
```

An account in GitOps (the Secret `robot-main-credentials` with `login`
and `password` exists in `infra`):

```yaml
accounts:
  - name: robot-main
    namespace: infra
    type: hetzner-robot
    existingSecret: robot-main-credentials
    syncInterval: 30m
    hostLabels:
      env: prod
```

Sign-in with Entra ID behind that Ingress, for the members of two of
the tenant's groups, named by their object IDs (the Secret
`meshi-idp-corp` with the key `client-secret` exists in meshi's
namespace):

```yaml
api:
  trustedProxies: [10.244.0.0/16]
  auth:
    publicURL: https://meshi.example.com
    identityProviders:
      - id: corp
        displayName: Example Corp
        clientID: 6731de76-14a6-49ae-97bc-6eba6914391e
        clientSecretRef:
          name: meshi-idp-corp
          key: client-secret
        maxAuthAge: 15m
        entra:
          tenantID: 5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d
          allowedGroups:
            - 0b6f3c1e-5d43-4c2c-9a3e-0c0f4c5e2a11
            - 7d2e9a40-1c6b-4f0e-8a5d-3b9c2e1f6a74
    roleBindings:
      - name: platform-admins
        role: admin
        namespaces: ["*"]
        subjects:
          - kind: Group
            provider: corp
            name: 0b6f3c1e-5d43-4c2c-9a3e-0c0f4c5e2a11
      - name: platform-viewers
        role: viewer
        namespaces: [infra]
        subjects:
          - kind: Group
            provider: corp
            name: 7d2e9a40-1c6b-4f0e-8a5d-3b9c2e1f6a74
```

Local users with a first administrator of another name, and a shared token
for scripts:

```yaml
api:
  auth:
    signIn: two-factor
    tokens:
      enabled: true
    local:
      bootstrap:
        username: alice
```

The first administrator's one-time password is in the Secret
`meshi-auth-bootstrap`; they make the other users and their role bindings in
the UI.

`ci/*-values.yaml` hold the value sets CI renders and validates.

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| nameOverride | string | `""` | Override the chart's name (the label `app.kubernetes.io/name`). |
| fullnameOverride | string | `""` | Override the name of the objects. By default it is the release name, with `-meshi` appended unless the release name holds `meshi`. |
| commonLabels | object | `{}` | Labels added to every object the chart makes. |
| image.repository | string | `"ghcr.io/ofzhur/meshi"` | The image of meshi (multi-arch: linux/amd64, linux/arm64). |
| image.tag | string | `""` | The image tag; the chart's appVersion when empty. |
| image.digest | string | `""` | The image digest (`sha256:...`); when set it pins the image, the tag stays for the reader. |
| image.pullPolicy | string | `"IfNotPresent"` | The image pull policy. |
| imagePullSecrets | list | `[]` | Secrets to pull the image with (`[{name: regcred}]`). |
| replicaCount | int | `1` | Replicas of meshi. The API and the UI run in every replica; the sync worker and the host operations in the leader only. |
| leaderElection.enabled | bool | `true` | Leader election (`--leader-elect`), with the Lease in the release's namespace. Keep it on: two replicas without it would both sync accounts and run operations. |
| watchNamespaces | list | `[]` | Namespaces meshi watches for accounts, hosts and OS profiles (`--watch-namespaces`); empty: all of them. With namespaces here and `rbac.scope` `auto`, meshi's rights are granted with a Role in each of them instead of a ClusterRole. |
| defaultNamespace | string | `""` | The namespace of meshi's accounts, hosts and OS profiles (`--default-namespace`): the UI and the API put new accounts and profiles there, and so do the `accounts` below that name none. Empty: the first of `watchNamespaces`, else `default`. |
| multiNamespace | bool | `false` | Show namespaces in the UI even while every account, host and OS profile is in one (`--multi-namespace`): the namespace switcher, the namespace field of the dialogs that add an account or a profile, and the namespace of each account, host and profile. Without it, the UI shows them once accounts, hosts or OS profiles are in several namespaces, or `watchNamespaces` names several. It changes no permission and nothing meshi watches. |
| clusters.namespaces | list | `[]` | Namespaces whose clusters (Cluster API) may take servers of `defaultNamespace` (`--cluster-namespaces`); empty: no clusters. Whoever may create a MeshiMachine in one of them may take every free server, so list namespaces that hold clusters and nothing else: never one of the inventory. meshi has such a server written over, and erases its disks when the machine goes. Where meshi's rights are Roles (`rbac.scope`), the chart writes one into each of them, which must exist. |
| defaultSyncInterval | string | `"15m"` | The sync interval of an account that sets none (`--default-sync-interval`), a Go duration of at least 1m. |
| maxConcurrentOperations | int | `4` | How many host operation steps run at once (`--max-concurrent-operations`): an operation of one step is one step; one of several takes a worker only while a step runs. |
| maxAutomaticOperationsPerAccount | int | `2` | How many hosts of an account meshi acquires by itself at once (`--max-automatic-operations-per-account`). All accounts together have one fewer than `maxConcurrentOperations` (at least 1), so that a person's request does not wait for them; with `maxConcurrentOperations: 1` it can. |
| acquisition.enabledForNewAccounts | bool | `true` | Whether the hosts of an account added in the UI or over the API that does not say so itself (`--acquisition-for-new-accounts`) are acquired: meshi logs in to a host, checks its disks and memory, and makes it Available only then. To the servers that are there when the account is added it logs in only when somebody asks for it, to those that come later by itself. Such an account with an SSH key also has its servers wait in the ISP's rescue system: a host is Available only there, and meshi moves its server back after a restart. `false` turns both off. It does not apply to the `accounts` below, which say it themselves, nor to accounts that exist. |
| ump.storage | string | `""` | The storage of the published OS profiles (`--ump-storage`): the base URL, `http` or `https`, of ump's storage or of a mirror of it, readable without credentials. Empty: ump's own, `https://ump.zhurko.de/dl`. |
| ump.rescueVersion | string | `""` | The version of ump's rescue image an install loads (`--ump-rescue-version`), from the storage above. Its installer must run detached. Empty: the version this meshi was built and tested with. |
| extraArgs | list | `[]` | Further arguments for meshi, such as `--zap-log-level=debug`. |
| extraEnv | list | `[]` | Further environment variables of meshi's container. |
| api.allowedHosts | list | `[]` | Host names the API answers (`--allowed-hosts`), besides the ones the chart adds: the Service's names, `localhost`, `127.0.0.1`, `::1`, the Ingress hosts and the host of `api.auth.publicURL`. A request for another host gets `421`. Host names and IP addresses, without scheme, port or path. |
| api.trustedProxies | list | `[]` | Proxies in front of meshi (CIDRs or addresses, `--trusted-proxies`), such as the Ingress controller's pods: meshi takes the client's address from their `X-Forwarded-For`, for the audit log and the throttles. Empty: every client is the proxy's address. |
| api.auth.mode | string | `"token"` | `token`: every request authenticates: shared bearer tokens of the roles `admin` and `viewer`, and sign-in sessions when `publicURL` is set (`--auth-mode token`). `none`: no authentication, every request is admin's (`--auth-mode none`): only behind an authenticating proxy that nothing can go around (see `networkPolicy.apiFrom`). |
| api.auth.signIn | string | `""` | How people sign in. `two-factor`: with a name, a password and a code from an authenticator app; meshi makes the first administrator `admin` with a one-time password, and no shared token is accepted unless `tokens.enabled` asks for one. `password`: the same without the code, and with passwords of at least 15 characters. `token`: with the shared tokens, and with what `publicURL`, `local` and `identityProviders` say. Empty: `two-factor` for a new release, else as the release has it; an upgrade never changes it by itself. Where the chart cannot know (`helm template`, Argo CD) or sign-in for people needs more (an Ingress without TLS, `api.allowedHosts`, a Service that is not `ClusterIP`, accounts in the release's own namespace, `existingSecret`), empty is `token`, and NOTES says what to set (docs/helm.md#how-people-sign-in). |
| api.auth.existingSecret | string | `""` | An existing Secret, in the release's namespace, holding the tokens under the keys `admin` and `viewer` (an empty or missing key turns that role off; a token shorter than 32 characters is refused). Empty: the chart creates `<fullname>-api-tokens` with a random token per role, where tokens are accepted, and keeps them across upgrades. Set it when the chart is rendered without access to the cluster (`helm template`, Argo CD) and tokens are wanted: kept tokens cannot be looked up there. |
| api.auth.allowUnrestrictedNone | bool | `false` | With `mode` `none`, render even without a NetworkPolicy that lets only your proxy reach meshi's API port (`networkPolicy.enabled` and `networkPolicy.apiFrom`); the chart refuses that otherwise. Without one, every pod in the cluster can call meshi as admin: set it only when something else limits who reaches meshi (a service mesh's policy). |
| api.auth.proxyUserHeader | string | `""` | With `mode` `none`: the request header in which the proxy names the person (`X-Auth-Request-Email` from oauth2-proxy), for the audit log (`--proxy-user-header`). It gives no role. meshi reads it only from `api.trustedProxies`, which must be set; refused with `allowUnrestrictedNone`. |
| api.auth.tokens.enabled | bool | true; for `signIn` `two-factor` and `password` as the release has it | Accept the shared tokens `admin` and `viewer`. false: none (`--tokens-dir=`); then `signIn: two-factor`, or `publicURL` and a provider or local users are needed. Empty (`""`): true, but with `signIn` `two-factor` or `password` only the tokens that the release accepts already, or those of `existingSecret`. true makes tokens in such a release too, for scripts. `null` is false. |
| api.auth.tokens.uiSignIn | bool | `true` | Show the token field on the sign-in page when sessions are on. Tokens work as bearer tokens for scripts either way. |
| api.auth.publicURL | string | `""` | meshi's address in people's browsers, such as `https://meshi.example.com` (plain `http://` only on `localhost`, `127.0.0.1` or `[::1]`, for a port-forward). Turns on sign-in sessions; needed for identity providers and local users. The chart then renders `auth.yaml` from the values below into the ConfigMap `<fullname>-auth`. Empty: with `signIn` `two-factor` or `password`, `https://` and the Ingress' first host when `ingress.tls` names it, else `http://localhost:8080` for a port-forward; otherwise shared tokens only. |
| api.auth.existingConfigMap | string | `""` | A ConfigMap in the release's namespace with the key `auth.yaml` (an AuthConfig, docs/authentication.md) to use instead of the one the chart renders; `publicURL` and everything below are then left to that file. Mounted as optional: until it exists, shared tokens only. |
| api.auth.sessions.idleTimeout | string | `"15m"` | Sign out after this long without activity (1m-8h; PCI DSS 8.2.8 asks for 15m at most). |
| api.auth.sessions.absoluteTimeout | string | `"8h"` | Sign out this long after signing in, active or not (15m-24h). |
| api.auth.sessions.maxPerUser | int | `5` | Sessions per user (1-50); the oldest ends when one more starts. |
| api.auth.sessions.keyRotationInterval | string | `"720h"` | A new session signing key this often (24h-8760h). Sessions go on across a rotation. |
| api.auth.sessions.codeValidFor | string | `"15m"` | How long a code from the authenticator app counts after it was typed (15m-1h). For what lets somebody in or gives a right meshi asks for a new one after that. |
| api.auth.terminal.enabled | bool | `false` | Terminals on hosts: whoever signed in and has the role `admin` opens a shell on a server in meshi, with a second factor that they proved in the last 15 minutes (`sessions.codeValidFor`). Needs people who sign in (`signIn`, `publicURL`). While it is on, whoever cannot prove their second factor again cannot change who may sign in either (docs/security.md#the-terminal). |
| api.auth.terminal.maxDuration | string | `"1h"` | A terminal ends after this long, unless its person proves their second factor again (5m-24h). It never outlives their session. |
| api.auth.terminal.idleTimeout | string | `""` | A terminal ends after this long without a key (1m-8h; PCI DSS 8.2.8 asks for 15m at most). Empty: as `sessions.idleTimeout`. |
| api.auth.users.inactiveAfter | string | `"2160h"` | Deactivate users without a sign-in for this long (7 to 365 days, or 0s for never; PCI DSS 8.2.6 asks for 90 days at most). |
| api.auth.throttle.failuresPerAddress | int | `30` | Failed authentications per client address in 10 minutes (5-1000); more get `429`. |
| api.auth.local.enabled | bool | `false` | Local users, with passwords and TOTP, managed in the UI. With `signIn` `two-factor` or `password`, which a new release keeps, they are on whatever this says: for an identity provider alone set `signIn: token` and `tokens.enabled: false`. |
| api.auth.local.bootstrap.username | string | `""` | Create this user as the first administrator (`user-admin` and `admin` in all namespaces), with a one-time password in the Secret `meshi-auth-bootstrap`, on a fresh installation (no local user, and no role binding that gives `access.manage`), such as `admin`, which it is when empty with `signIn` `two-factor` or `password`. meshi gives the user role bindings of their own: after that the name does nothing, and removing or changing it takes no role away. |
| api.auth.local.mfa.required | bool | `true` | Require TOTP for local users (PCI DSS 8.4). `signIn: password` turns it off; false is refused with `signIn: two-factor`, which a new release has. |
| api.auth.local.password.minLength | int | `12` | The shortest password (8-64; 12 with MFA, 15 without, as the floors). With `signIn` and without MFA, 12 becomes 15. |
| api.auth.local.password.maxLength | int | `128` | The longest password (64-1024). |
| api.auth.local.password.composition | string | `"letters-and-digits"` | `letters-and-digits` (PCI DSS 8.3.6) or `none` (NIST SP 800-63B: the length alone). |
| api.auth.local.password.history | int | `4` | Earlier passwords a new one may not repeat (0-24). |
| api.auth.local.password.maxAge | string | `"0s"` | Passwords expire after this long (1 to 365 days); 0s: never, which is below its floor (PCI DSS 8.3.9) when MFA is off. |
| api.auth.local.password.temporaryLifetime | string | `"24h"` | How long a temporary password from a reset or the bootstrap works (1h-168h). |
| api.auth.local.lockout.attempts | int | `10` | Failed sign-ins in a row that lock a user (1-100). |
| api.auth.local.lockout.duration | string | `"30m"` | How long a lock lasts (1m-24h). |
| api.auth.local.hash.algorithm | string | `"argon2id"` | `argon2id`, or `pbkdf2-sha256` where only FIPS-approved algorithms may be used. |
| api.auth.identityProviders | list | `[]` | Identity providers: `{id, displayName, <preset>: {...}, clientID, clientSecretRef: {name, key}, clientSecretExpires, requireMFA, requireACR, maxAuthAge, logout, extraScopes, extraAuthParams, caConfigMap: {name, key}}`, with exactly one preset of `google`, `github`, `entra`, `gitlab`, `okta`, `keycloak` and `oidc` (docs/authentication.md#identity-providers). The client secret is a Secret in the release's namespace; `caConfigMap` names a ConfigMap there with the CA bundle of a provider with a private CA. The redirect URI to register at the provider is `<publicURL>/auth/callback/<id>`. |
| api.auth.roleBindings | list | `[]` | Role bindings in the configuration: `{name, role, namespaces, subjects: [{kind, provider, name}], description}`. `role` is `viewer`, `operator`, `admin` or `user-admin`; `kind` is `User`, `Group`, `Email` or `Subject`. Shown read-only in the UI. |
| api.auth.audit.reads | bool | `false` | Also record every authenticated read in the audit log (meshi's stderr, JSON lines). Changes are always recorded. |
| service.type | string | `"ClusterIP"` | The type of the Service of the API and the UI. |
| service.port | int | `80` | The Service's port of the API and the UI (named `http`, to the container's 8080). |
| service.annotations | object | `{}` | Annotations of the Service. |
| metrics.enabled | bool | `true` | Serve Prometheus metrics on the container's port 8082 (`--metrics-bind-address=:8082`); false turns them off (`--metrics-bind-address=0`). |
| metrics.service.enabled | bool | `false` | Put the metrics port (8082, named `metrics`) on the Service too. The ServiceMonitor does so by itself. |
| metrics.serviceMonitor.enabled | bool | `false` | Make a ServiceMonitor (Prometheus Operator) for the metrics, when the cluster serves `monitoring.coreos.com/v1`. |
| metrics.serviceMonitor.force | bool | `false` | Make the ServiceMonitor even when the cluster does not serve `monitoring.coreos.com/v1` (as `helm template` does not know). |
| metrics.serviceMonitor.labels | object | `{}` | Labels of the ServiceMonitor, for the Prometheus' `serviceMonitorSelector`. |
| metrics.serviceMonitor.interval | string | `""` | Scrape interval; Prometheus' own when empty. |
| metrics.serviceMonitor.scrapeTimeout | string | `""` | Scrape timeout; Prometheus' own when empty. |
| metrics.serviceMonitor.relabelings | list | `[]` | Relabelings of the scrape's targets. |
| metrics.serviceMonitor.metricRelabelings | list | `[]` | Relabelings of the scraped samples. |
| ingress.enabled | bool | `false` | Make an Ingress for the API and the UI. Serve meshi at the root of a host name of its own, with TLS. |
| ingress.className | string | `""` | The IngressClass. |
| ingress.annotations | object | `{}` | Annotations of the Ingress. With ingress-nginx, keep the live event stream open: `nginx.ingress.kubernetes.io/proxy-buffering: "off"` and `nginx.ingress.kubernetes.io/proxy-read-timeout: "3600"`. |
| ingress.hosts | list | `[{"host":"meshi.example.com","paths":[{"path":"/","pathType":"Prefix"}]}]` | Host names and their paths. |
| ingress.tls | list | `[]` | TLS of the Ingress (`[{secretName: meshi-tls, hosts: [meshi.example.com]}]`). |
| serviceAccount.create | bool | `true` | Make meshi's ServiceAccount. |
| serviceAccount.name | string | `""` | The ServiceAccount's name; the full name when empty. With `create` false, name the ServiceAccount meshi runs as (required with `rbac.create`: the chart does not grant meshi's rights to the namespace's `default` ServiceAccount). |
| serviceAccount.annotations | object | `{}` | Annotations of the ServiceAccount. |
| rbac.create | bool | `true` | Grant meshi's rights: its custom resources, Secrets and events where accounts are, Leases and events in the release's namespace. |
| rbac.scope | string | `"auto"` | `auto`: a Role in each of `watchNamespaces` when it has any, else a ClusterRole. `cluster`: a ClusterRole always. `namespaced`: a Role in each of `watchNamespaces` (which must then have some). |
| rbac.extraRules | list | `[]` | Further rules for meshi's (Cluster)Role. |
| crds.install | bool | `true` | Install and upgrade the CRDs with the release: `MeshiAccount`, `MeshiHost`, `MeshiHostDisks` and `MeshiOSProfile`, `MeshiCluster`, `MeshiMachine` and `MeshiMachineTemplate` for Cluster API, and `MeshiUser`, `MeshiRoleBinding` and `MeshiSession` of sign-in. They are templates, not in `crds/`, so `helm upgrade` updates them. |
| crds.keep | bool | `true` | Keep the CRDs when the release is uninstalled (`helm.sh/resource-policy: keep`); deleting a CRD deletes every account, host and OS profile, or every user, role binding and session. |
| accounts | list | `[]` | Accounts to create with the release, for GitOps. Each names a Secret that exists in its namespace: `{name, namespace, type, existingSecret, description, syncInterval, paused, hostLabels, inspection: {existingSecret, existingPasswordSecret, passwordToNewHostKey, user, port, auto, registerKey}, acquisition: {enabled, rescue: {required, newServers, trustFirstHostKey}}, keep}`. `type` is `hetzner-robot` or `hetzner-cloud`; `namespace` defaults to the default namespace; `keep: true` leaves the account (and its hosts) in place when it is removed from this list or the release is uninstalled. `acquisition: {enabled: true}` has the account's hosts acquired before they are Available; without `acquisition` they are not, whatever `acquisition.enabledForNewAccounts` says. `acquisition.rescue.required: true` has a host be Available only while its server waits in the ISP's rescue system, ready for an install: it needs `acquisition.enabled: true` and a key Secret, and the hosts whose servers do not wait there become Pending until somebody moves them; it restarts none. A server that restarts while it waits there is moved back by meshi, at most 3 times in 24 hours. Without the value an account from here never requires it. `acquisition.rescue.newServers: true`, which needs `required: true`, has meshi move a new server there by itself: it restarts one that takes the account's key and holds nothing but a fresh system, which may be erased then. Do not order servers with that key that meshi is not to have (docs/accounts.md, "New servers by themselves"). Without the value meshi moves none, unless somebody turned it on in the UI. `acquisition.rescue.trustFirstHostKey: true` trusts the first host key that a Hetzner Cloud rescue system shows which meshi started: acquiring a host through it, leaving it there and installing need that there, and no password goes anywhere because of it. `inspection` needs a key Secret (`existingSecret`, key `ssh-privatekey`), a password Secret (`existingPasswordSecret`, key `password`) or both; with both meshi tries the key first. `passwordToNewHostKey: true` lets the password go to a server whose host key no inspection has recorded yet: someone between meshi and the server at that first connection gets the password (docs/security.md). It also allows what `acquisition.rescue.trustFirstHostKey` does. `registerKey: true` has each sync register the public half of the account's key at the ISP when it is not there, so that you can choose it when you order a server; without it the chart leaves the setting alone, which is off until somebody turns it on in the UI. The same holds for `passwordToNewHostKey`; a `false` goes into the account like a `true`. `paused: true` pauses the account; a `false` does not resume one that somebody paused in the UI (docs/helm.md, "Accounts from values"). Accounts are rendered once the cluster serves the CRDs: on a first install that also installs them, run `helm upgrade` once more (NOTES says so). |
| createNamespace | bool | `false` | Make the release's namespace as an object of the chart. Off for `helm install --create-namespace`; on for static manifests (hack/release-manifests.sh). |
| resources | object | `{"limits":{"memory":"384Mi"},"requests":{"cpu":"50m","memory":"96Mi"}}` | Resources of meshi's container. |
| podSecurityContext | object | `{"fsGroup":65532,"runAsGroup":65532,"runAsNonRoot":true,"runAsUser":65532,"seccompProfile":{"type":"RuntimeDefault"}}` | The pod's security context. |
| securityContext | object | `{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]},"readOnlyRootFilesystem":true,"runAsNonRoot":true,"seccompProfile":{"type":"RuntimeDefault"}}` | The container's security context. |
| livenessProbe | object | `{"failureThreshold":3,"httpGet":{"path":"/healthz","port":"health"},"initialDelaySeconds":15,"periodSeconds":20,"timeoutSeconds":5}` | The liveness probe (on the health port, 8081). |
| readinessProbe | object | `{"failureThreshold":3,"httpGet":{"path":"/readyz","port":"health"},"initialDelaySeconds":5,"periodSeconds":10,"timeoutSeconds":5}` | The readiness probe (on the health port, 8081). |
| terminationGracePeriodSeconds | int | `30` | Seconds the pod has to stop (meshi finishes its HTTP requests and hands over the lease). |
| podAnnotations | object | `{}` | Annotations of the pod. |
| podLabels | object | `{}` | Labels of the pod. |
| priorityClassName | string | `""` | The pod's PriorityClass. |
| nodeSelector | object | `{}` | Node selector of the pod. |
| tolerations | list | `[]` | Tolerations of the pod. |
| affinity | object | `{}` | Affinity of the pod. |
| topologySpreadConstraints | list | `[]` | Topology spread constraints of the pod; the selector defaults to the pod's labels when a constraint has none. |
| extraVolumes | list | `[]` | Further volumes of the pod. |
| extraVolumeMounts | list | `[]` | Further volume mounts of meshi's container. |
| podDisruptionBudget.enabled | bool | `false` | Make a PodDisruptionBudget (useful with more than one replica). |
| podDisruptionBudget.minAvailable | string | `""` | Pods that must stay up; takes precedence over `maxUnavailable` when set. |
| podDisruptionBudget.maxUnavailable | int | `1` | Pods that may be down at once. |
| networkPolicy.enabled | bool | `false` | Make a NetworkPolicy for meshi's pods. |
| networkPolicy.apiFrom | list | `[]` | Who may reach the API and the UI (port 8080): NetworkPolicy peers (`podSelector`, `namespaceSelector`, `ipBlock`). Empty: everyone. With `api.auth.mode` `none`, allow the authenticating proxy only. |
| networkPolicy.metricsFrom | list | `[]` | Who may scrape the metrics (port 8082). Empty: everyone. |
| networkPolicy.egress.enabled | bool | `false` | Restrict meshi's outbound traffic too: DNS, the Kubernetes API, HTTPS (the ISP APIs and the storage of the published OS profiles), SSH (inspection) and port 50000 (the end of an install of Talos) to `to`, plus `extraRules`. |
| networkPolicy.egress.to | list | `[{"ipBlock":{"cidr":"0.0.0.0/0","except":["169.254.0.0/16"]}},{"ipBlock":{"cidr":"::/0","except":["fe80::/10"]}}]` | Where HTTPS, SSH and port 50000 may go. Everywhere but the link-local range by default; narrow it to your servers' and the APIs' ranges. |
| networkPolicy.egress.apiServerTo | list | `[]` | Where the Kubernetes API server is (peers). Empty: anywhere on `apiServerPorts`, which lets HTTPS go anywhere too; set it to the API server's addresses (`kubectl get endpointslices -l kubernetes.io/service-name=kubernetes`) to make `to` count. |
| networkPolicy.egress.apiServerPorts | list | `[443,6443]` | Ports of the Kubernetes API server: the Service's 443 and the API server's own (6443 mostly), which NetworkPolicies see after the Service's translation. |
| networkPolicy.egress.sshPorts | list | `[22]` | SSH ports of the servers meshi inspects. |
| networkPolicy.egress.extraRules | list | `[]` | Further egress rules: for an `ump.storage` over plain `http` or on a port other than 443, for example. |
| tests.image.repository | string | `"docker.io/curlimages/curl"` | Image of the `helm test` pod (curl). |
| tests.image.tag | string | `"8.17.0"` | Tag of the `helm test` image. |
| tests.image.pullPolicy | string | `"IfNotPresent"` | Pull policy of the `helm test` image. |
