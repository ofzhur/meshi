<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Authentication

Who may use meshi's UI and API, and what they may do. People sign in as
themselves: as local users with a password and a TOTP code, which is what a
new release of the chart ([getting started](getting-started.md)) and a new
meshi [without Kubernetes](install.md#sign-in-for-people) have, or through
your identity provider (Google, GitHub, Microsoft Entra ID, GitLab, Okta,
Keycloak, Auth0 or any other OpenID Connect provider). Role bindings give
them roles per namespace. Scripts use two shared tokens, `admin` and
`viewer`, where they are turned on; older installations may have nothing
else.

This page covers the sign-in methods, roles and bindings, sessions,
local users, the setup of each identity provider, auth mode `none`
behind a proxy, runbooks for lost access, and the errors people see.
[Security](security.md) has the threat model, the cookies, the audit
log and its events. Every value of the chart is in
[its README](../charts/meshi/README.md).

The examples use the release `meshi` in the namespace `meshi-system`,
and `https://meshi.example.com` as the address people open meshi at.

## Sign-in methods

| Method | On when | For | What it gives |
|---|---|---|---|
| Shared tokens `admin` and `viewer` | `api.auth.tokens.enabled: true`, or `api.auth.signIn: token`, which a release from before `api.auth.signIn` has; without Kubernetes [where somebody has made one](install.md#a-token-for-a-script), or with `--sign-in=token` | scripts, break-glass | the role `admin` or `viewer` in every watched namespace; never the management of users and bindings |
| Identity providers | `api.auth.publicURL` and `api.auth.identityProviders` | people, in production | the roles of the bindings that name the person |
| Local users | a new release (`api.auth.signIn: two-factor`), or `api.auth.publicURL` and `api.auth.local.enabled`; without Kubernetes from the first start | people where there is no identity provider; break-glass | the roles of the bindings that name the user |
| Auth mode `none` | `api.auth.mode: none` | behind an authenticating proxy | `admin` for every request |

Shared tokens, identity providers and local users can be on at once.
Auth mode `none` excludes the others: the chart refuses it together with
`publicURL`. [How people sign in](helm.md#how-people-sign-in) says which of
these a new release of the chart has, and that an upgrade changes nothing.

### Without publicURL: shared tokens only

This is a release with `api.auth.signIn: token`, or one from before that
value; without Kubernetes a meshi with `--sign-in=token`, or with a
database from before that flag. The
sign-in page asks for an API token; the UI keeps it in the tab's
`sessionStorage` and sends it as a bearer token. No cookie is set or
read. meshi reads and creates no `MeshiUser`, `MeshiRoleBinding` or
`MeshiSession`, and the chart renders no `auth.yaml` and no Role for
them.

These hold with or without sign-in:

- A token file shorter than 32 characters turns its role off, with an
  ERROR line that names the file. The chart makes tokens of 48
  characters; `openssl rand -hex 32` makes one of 64.
- meshi answers only its own host names: the Service's names,
  `localhost`, `127.0.0.1`, `::1`, the Ingress hosts, the host of
  `publicURL` and `api.allowedHosts`. A request for another name gets
  `421 misdirected_host`.
- A request that changes something (`POST`, `PUT`, `PATCH`, `DELETE`)
  and carries no bearer token must carry the header `X-Meshi-CSRF: 1`,
  or it gets `403 csrf_header_missing`. The UI sends it. Scripts with a
  token need nothing more.
- 30 failed authentications from one client address in 10 minutes
  (`api.auth.throttle.failuresPerAddress`) get `429 too_many_failures`
  until the window ends.
- Event streams are capped: 10 per session, 50 per shared token role,
  500 in all (`429 too_many_streams`).

### With publicURL: sign-in sessions

`api.auth.publicURL` is the address people open meshi at:
`https://meshi.example.com`, or plain `http://` on `localhost`,
`127.0.0.1` or `[::1]` for a port-forward. A new release of the chart has it
from its Ingress, or `http://localhost:8080`. It turns on sign-in
sessions, and identity providers and local users need it. The chart
then renders `auth.yaml` into the ConfigMap `meshi-auth`, a Role
`meshi-auth` for meshi's users, bindings, sessions and sign-in Secrets
in `meshi-system`, and three ClusterRoles for people (see
[Rights in meshi's namespace](#rights-in-meshis-namespace)).

- People sign in with a provider's button, or with a local user's name
  and password. meshi keeps the session on the server (a `MeshiSession`)
  and gives the browser an `HttpOnly` cookie, `__Host-meshi-session`
  (`meshi-session` with an `http` publicURL).
- At `publicURL` a token typed into the UI is exchanged for a session
  (`POST /api/v1/auth/login/token`), and the UI forgets the token. The
  sign-in page shows the token field under **Use an API token**;
  `api.auth.tokens.uiSignIn: false` hides it, and where no shared token
  is set there is none. Tokens keep working as bearer tokens for scripts
  either way, and a bearer token never makes a session or a cookie.
- Sessions belong to the host of `publicURL`. A request for another
  host, such as a port-forward to an installation whose `publicURL` is
  its Ingress, gets no cookie and reads none: there the sign-in page
  offers the token field, when a shared token is set, and a link to
  `publicURL`.
- With an `http` publicURL, `localhost`, `127.0.0.1` and `[::1]` with its
  port are one place: local users sign in under each of them. The browser
  keeps the cookies of each name apart, so a person signs in once for each
  name they use. A sign-in with a provider starts at `publicURL` only,
  since the provider sends the browser back to that one address: under the
  other names the page has a link there. A shared token becomes a session
  at `publicURL` only, too. Under the other names it stays in its tab and
  goes with every request as a bearer token, as it does without
  `publicURL`; there `tokens.uiSignIn: false` does not hide the field.
- Without Kubernetes and without an `auth.yaml` nobody has written the
  publicURL: it is `http://127.0.0.1` with the port that meshi listens on.
  There every port of the three names counts, as a tunnel or a container
  may lead to meshi from another one.
- With an `http` publicURL the cookie of a local user's session is not
  enough: meshi also wants a value that only its own page has
  ([Sign-in over http](#sign-in-over-http)).
- `api.auth.tokens.enabled` turns the shared tokens on (`true`) and off
  (`false`, `--tokens-dir=`). In a new release they are off, unless its
  values say themselves how people sign in (`identityProviders`,
  `local.enabled` or `roleBindings`, as in the examples of this page): then
  they are on until you set `false`. The chart refuses `false` unless a
  provider or local users are on.

### Which credential counts

meshi looks at a request in this order:

1. In auth mode `token`, an `Authorization` header of any scheme is a
   bearer token: a shared token, or `401 invalid_token`. A cookie on the
   same request is ignored.
2. Otherwise, on the host of `publicURL` (with an `http` one under each
   name of this machine), the session cookie. For a local
   user's session with an `http` publicURL it needs the header
   `X-Meshi-Page` beside it, or it is `401 page_value_required`.
3. Otherwise `401 unauthorized`.

In auth mode `none` meshi reads neither: every request is `admin`'s.

## Turning sign-in on

A new release has it on. For one with the shared tokens,
`api.auth.signIn: two-factor` turns it on, with the address and the first
administrator that the [chart](helm.md#how-people-sign-in) finds; the tokens
go on working until `api.auth.tokens.enabled` is `false`. Below, the values
say each thing themselves: an Ingress with TLS, `publicURL`, the Ingress
controller as a trusted proxy, and a local bootstrap user who becomes
the first administrator.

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
  # The Ingress controller's pods: meshi takes the client's address
  # from their X-Forwarded-For, for the throttles and the audit log.
  trustedProxies: [10.244.0.0/16]
  auth:
    publicURL: https://meshi.example.com
    local:
      enabled: true
      bootstrap:
        username: admin
```

```console
$ helm upgrade --install meshi oci://ghcr.io/ofzhur/charts/meshi \
    --namespace meshi-system --create-namespace -f meshi-values.yaml
$ kubectl -n meshi-system get secret meshi-auth-bootstrap -o jsonpath='{.data.password}' | base64 -d; echo
```

Open `https://meshi.example.com`, sign in as `admin` with that password,
set up two-factor authentication and choose a new password. The notes
Helm prints say the same, with the redirect URIs and Secrets of the
providers in your values. The shared tokens are on beside it, in a new
release too: once you are in, turn them off with
`api.auth.tokens.enabled: false`, or keep them for scripts.

Without an Ingress, use the address of a port-forward:

```yaml
api:
  auth:
    publicURL: http://localhost:8080
    local:
      enabled: true
      bootstrap:
        username: admin
```

```console
$ kubectl -n meshi-system port-forward svc/meshi 8080:80
```

Open <http://localhost:8080>, or the same port on `127.0.0.1`. What is
different there: [Sign-in over http](#sign-in-over-http).

Without Kubernetes a new meshi has local users on from its first start, for
its own machine: `--sign-in` says with a second factor or without ([sign-in
for people](install.md#sign-in-for-people)). Every other setting, an
address with HTTPS among them, goes into an
[`auth.yaml`](reference.md#authyaml) that `--auth-config` names, and
sign-in works as this page says. meshi's own namespace is `meshi` there,
not `meshi-system`, and what this page does with `kubectl` the program
does with [commands](install.md#commands), which this page names beside
it. The first administrator's password, for example:

```console
$ meshi user initial-password
```

Things to know before you turn it on:

- **Trusted proxies.** Behind an Ingress, set `api.trustedProxies` to
  the controller's pod range. Without it every request seems to come
  from the controller, so the throttle of failed sign-ins counts all
  clients as one, and the audit log names the controller's address.
  NOTES warns when the Ingress is on and the list is empty.
- **meshi's namespace holds the sign-in objects.** With `publicURL` the
  chart refuses accounts in the release's namespace (by `accounts`, or
  through `defaultNamespace` and `watchNamespaces`), and the API refuses
  to create them there. Accounts that are there already keep working;
  meshi logs a WARNING that names them. Move them to another namespace.
- **The CRDs.** The chart installs `meshiusers`, `meshirolebindings`
  and `meshisessions` (`auth.meshi.zhurko.de`) with the others
  (`crds.install`). Without them meshi logs an ERROR ("sign-in sessions
  stay off"), keeps to the shared tokens and tries again every minute.
- **Egress.** meshi talks to each identity provider over HTTPS. With
  `networkPolicy.egress.enabled`, allow the providers' addresses on port
  443 in `networkPolicy.egress.extraRules`, or keep them inside
  `networkPolicy.egress.to`. Behind an outbound proxy, set `HTTPS_PROXY`
  and `NO_PROXY` in `extraEnv`. Otherwise the provider stays
  "Unavailable".

What meshi makes in `meshi-system` once sessions are on:

| Object | What for |
|---|---|
| Secret `meshi-auth-keyring` | the keys that sign session records and seal sign-in cookies; made by the first replica that needs it |
| Secret `meshi-auth-bootstrap` | the bootstrap user's one-time password, until it is used or expires |
| Secrets `meshi-auth-users-<uid>` | a local user's password hash, earlier hashes, TOTP seed and recovery code hashes |
| Secrets `meshi-auth-resets-<uid>` | the temporary password of a reset through Kubernetes |
| `MeshiUser` (`muser`) | local users, and provider users at their first sign-in that a binding allows |
| `MeshiRoleBinding` (`mrb`) | bindings made in the UI, through the API or with kubectl |
| `MeshiSession` (`msess`) | one per session |

`kubectl -n meshi-system get meshi-auth` lists the three kinds at once.
meshi's own Secrets carry the label `meshi.zhurko.de/system-secret`
and the annotation `meshi.zhurko.de/system-item`; meshi uses a Secret
of one of these names only when it carries both.

### Sign-in over http

A browser sends the cookies of `http://localhost:8080` to every port of
`localhost`: any other program that serves on your machine gets them when
the browser opens it. So over `http` the session of a local user needs a
second value, which meshi gives only to the page that signed in. The page
keeps it in its tab, as the UI keeps a typed token without `publicURL`,
and sends it with each request. The cookie alone opens nothing.

- **A new tab** asks the other tabs of the same address for the value, and
  is signed in when one of them answers. When none is open any more, or
  the browser does not let tabs talk to each other, it asks you to sign
  in: "On an http address a sign-in belongs to the tab it was made in.
  Sign in again in this one."
- **After an update** from a meshi without this value everybody who signed
  in over `http` signs in once more. A page that was open before is of
  the old meshi: reload it.
- **A script** that signs in over `http` and uses the cookie sends the
  value too ([API](api.md#credentials)). A script with a bearer token
  needs nothing.

This holds for local users. The session of a provider user, and one made
with a shared token, still go by the cookie alone over `http`: use those
on a machine whose programs you trust, or use `https`. With `https`
nothing of this is needed: the browser sends the cookie to meshi's own
address only, and meshi asks for no value.

**From another computer** `http://localhost:8080` leads to that computer, and
not to meshi. The sign-in page says so when it is opened under a name or an
address that is not `publicURL`: accounts do not work there. These get you to
where they do, and you keep them open while you work:

```console
$ kubectl -n meshi-system port-forward svc/meshi 8080:80      # Kubernetes
$ ssh -L 8080:127.0.0.1:8080 <the machine that runs meshi>    # everywhere else
```

Then open `http://localhost:8080`. The first number is the port on your side:
it has to be the port of `publicURL`. Only a meshi [without an
`auth.yaml`](install.md#sign-in-for-people) takes any. The last number of `ssh`
is the port that meshi has on its machine: with a container the one that is
published there, such as 9000 of `9000:8080`. For more than one person, or for
good, put HTTPS in front and set `publicURL` to that address.

### auth.yaml without the chart's values

meshi reads its sign-in settings from one file, `auth.yaml` (kind
`AuthConfig`, flag `--auth-config`). The chart renders it from
`api.auth`; with `api.auth.existingConfigMap` it mounts a ConfigMap of
yours instead, and the clusterctl components always mount the optional
ConfigMap `meshi-auth`. Without Kubernetes and without the flag there is no
file: meshi has the few settings of [`--sign-in`](install.md#sign-in-for-people)
built in. The file has the same settings as the values,
plus `allowedHosts` and `trustedProxies`, which the chart passes as
flags:

```yaml
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: AuthConfig
publicURL: https://meshi.example.com
allowedHosts: [meshi.internal.example.com]
trustedProxies: [10.244.0.0/16]
tokens:
  uiSignIn: true
sessions:
  idleTimeout: 15m
  absoluteTimeout: 8h
  maxPerUser: 5
  keyRotationInterval: 720h
  codeValidFor: 15m
terminal:
  enabled: false
  maxDuration: 1h
  idleTimeout: 15m
users:
  inactiveAfter: 2160h
throttle:
  failuresPerAddress: 30
local:
  enabled: true
  bootstrap:
    username: admin
  mfa:
    required: true
  password:
    minLength: 12
    maxLength: 128
    composition: letters-and-digits
    history: 4
    maxAge: 0s
    temporaryLifetime: 24h
  lockout:
    attempts: 10
    duration: 30m
  hash:
    algorithm: argon2id
identityProviders:
  - id: corp
    displayName: Example Corp
    entra:
      tenantID: 5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d
      groupsFrom: groups
    clientID: 6731de76-14a6-49ae-97bc-6eba6914391e
    clientSecretRef: {name: meshi-idp-corp, key: client-secret}
    clientSecretExpires: "2027-06-30"
    maxAuthAge: 15m
roleBindings:
  - name: platform-admins
    role: admin
    namespaces: ["*"]
    subjects:
      - {kind: Group, provider: corp, name: 0b6f3c1e-5d43-4c2c-9a3e-0c0f4c5e2a11}
audit:
  reads: false
```

```console
$ kubectl -n meshi-system create configmap meshi-auth --from-file=auth.yaml
```

- meshi reads the file at start and every 10 seconds. The kubelet
  updates a mounted ConfigMap within a minute or two, so a change takes
  effect within that. With the chart's own ConfigMap the pods also roll
  on a change.
- meshi reads strictly: an unknown field, or a key given twice, refuses
  the file. A refused file is logged (`auth configuration refused`),
  recorded as `auth.config.rejected`, and sets
  `meshi_auth_config_valid` to 0; the last valid file stays in use. A
  file refused at start, or no file at all, means shared tokens only.
- Durations are Go durations (`15m`, `8h`, `2160h`); there is no `d`.
- Quote namespace names that YAML reads as booleans: `["on"]`, `["no"]`.
- `go run ./hack/authconfig FILE` in a checkout checks rendered
  manifests with meshi's own reader.

The components that clusterctl applies ([Cluster API](cluster-api.md))
mount the ConfigMap `meshi-auth` when it exists, so the command above
turns sign-in on there too; put `allowedHosts` and `trustedProxies`
into the file. Auth mode `none`, `--proxy-user-header` and provider CA
bundles need flags or volumes that those components do not set.

### Settings below their floor

Each setting has a range and a floor. A value outside the range refuses
the file. A value weaker than its floor (PCI DSS v4.0.1, or NIST SP
800-63B-4 where it asks for more) is accepted, and meshi says so: a
WARNING line at start and at every reload
(`WARNING auth setting below its floor: lockout.attempts=20, floor 10 (PCI DSS 8.3.4)`),
the metric `meshi_auth_config_below_floor{setting}`, the list
`auth.belowFloor` in `GET /api/v1/info` for people with `access.read`,
and the UI's
**Administration → Settings** page, which also says of each way to sign in
[what stands against a stolen password or session](ui.md#roles-and-settings).
NOTES lists them after an install
or upgrade. A setting at its floor is not a claim that an installation
meets either standard.

## Roles and permissions

meshi has four built-in roles. A route needs one permission, in the
namespace of the object it touches.

| Permission | What it allows |
|---|---|
| `inventory.read` | read accounts, hosts, what is on their disks, OS profiles (whole, their userdata included), the summary and the event stream of a namespace; ask what a decision about a server's disks would do (`POST .../disks/plan`) |
| `hosts.operate` | host actions without `force`: refresh, inspect, acquire, power-on, power-off, power-off-hard, reboot, reset; set-rdns, accept, acquire-rescue and hold with `hosts.update`, install, release and an inspect with `folders` with `hosts.install`; cancelling an operation, with the permissions its action needs |
| `hosts.update` | change a host's labels, settings, price and date (`PATCH`); archive and restore a host; with `hosts.operate`, set the reverse DNS of its addresses (the action `set-rdns`), accept a host that is not acquired (the action `accept`), acquire it through the ISP's rescue system, which restarts the server, and may leave it there (the action `acquire-rescue`), and leave a server alone (the action `hold`); take a decision about a server's disks back (`DELETE .../disks/decision`); set and remove a [login of the server's own](api.md#a-login-for-one-server) (`PUT` and `DELETE .../login`), which starts no login, and read the host key that the server shows (`POST .../login/host-key`) |
| `accounts.sync` | sync an account now |
| `hosts.install` | save a [decision about a server's disks](hosts.md#what-happens-to-a-servers-disks) (`PUT .../disks/decision`), one that lets others erase them too; with `hosts.operate`, [install an operating system](hosts.md#installing-an-operating-system) on a server (the action `install`), release a [held host](hosts.md#held-hosts-and-release) (the action `release`), and with `disks=free` free its disks for others, and ask for an `inspect` with `folders`, which measures the largest folders on its systems' roots. It is the permission for whoever installs systems and decides about disks |
| `hosts.force` | host actions with `force`; with `hosts.operate` and the action's own permission, cancelling an operation on a [claimed host](hosts.md#claimed-hosts) |
| `hosts.shell` | [a terminal on a server](#terminals-on-hosts), a shell as the user that meshi logs in as, while `terminal.enabled` is on; on the server that meshi itself runs on, only when it is held in all namespaces. For signed-in people alone |
| `hosts.delete` | delete a host, an archived one too |
| `accounts.write` | create, change and delete accounts and OS profiles, and set or replace the accounts' credentials |
| `access.read` | list users, role bindings, sessions, identity providers and the settings |
| `access.manage` | create and change users and bindings, reset credentials, end other people's sessions, run a test sign-in |

| Role | Permissions | Namespaces |
|---|---|---|
| `viewer` | `inventory.read` | listed, or all |
| `operator` | viewer, plus `hosts.operate`, `hosts.update`, `accounts.sync`, `hosts.install` | listed, or all |
| `admin` | operator, plus `hosts.force`, `hosts.shell`, `hosts.delete`, `accounts.write` | listed, or all |
| `user-admin` | `access.read`, `access.manage` | all only |

`user-admin` holds no inventory permission: a person who manages access
and runs hosts holds two bindings. The shared tokens hold `admin` and
`viewer` in every watched namespace and never `access.read` or
`access.manage`, so a token can never change who has access. Auth mode
`none` gives `admin` everywhere. `GET /api/v1/roles` lists the roles.

In the API, lists hold only the namespaces where the caller has
`inventory.read`. An object in a namespace the caller cannot read
answers `404`, as if it did not exist. A change the caller may not
make, in a namespace they can read, answers `403 forbidden` with the
permission and the namespace.

## Role bindings

A binding gives one role in a list of namespaces (or `"*"` for all) to
a list of subjects. Grants are computed again for every request, so a
new or changed binding applies at the next request.

| Subject kind | Fields | Matches | Allowed for |
|---|---|---|---|
| `User` | `name` | the `MeshiUser` of that name | local and provider users |
| `Group` | `provider`, `name` | a person whose provider listed that group at sign-in | every provider but Google |
| `Email` | `provider`, `name` | a person whose provider verified that email; the first subject seen is then pinned | Google, GitLab, Okta, Keycloak, and `oidc` with `emailVerified: required`; refused for Entra ID and GitHub |
| `Subject` | `provider`, `name` | the provider's stable ID of the person | every provider |

How they compare:

- Group names are the provider's own values, unprefixed. GitHub's are
  `<org>` and `<org>/<team-slug>`, compared without case, as GitHub
  does; every other provider's are compared as they are written.
- Emails are compared without case.
- Subjects are compared exactly. They are `sub` for Google, GitLab,
  Okta, Keycloak and generic OIDC, `<tid>/<oid>` for Entra ID, and the
  numeric user ID for GitHub.
- Groups and emails are compared in Unicode NFKC.

The groups a provider sends are read at sign-in and kept in the
session. A change of group membership at the provider applies at the
person's next sign-in.

### Where bindings come from

- **The configuration**: `api.auth.roleBindings` in the values, or
  `roleBindings` in `auth.yaml`. The UI shows them as "configuration",
  read-only; the API answers `409` to every change. They make the first
  administrator and bring back lost access with `helm upgrade`. Their
  names are reserved: the API refuses a new binding of the same name.
- **`MeshiRoleBinding` objects**, made in the UI (**Administration →
  Role bindings**), through the API (`/api/v1/rolebindings`) or with
  kubectl and GitOps. The UI's **YAML** button shows a binding as a
  manifest to keep in git.

```yaml
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: MeshiRoleBinding
metadata:
  name: team-a-operators
  namespace: meshi-system
spec:
  role: operator
  namespaces: [team-a]
  subjects:
    - kind: Group
      provider: corp
      name: 5f2e7a10-3c4b-4d5e-8f60-718293a4b5c6
    - kind: User
      name: alice
  description: Team A runs its own hosts.
  expiresAt: "2027-01-31T00:00:00Z"
```

A binding with `expiresAt` in the past grants nothing and is shown as
expired; meshi does not delete it. meshi reads `MeshiRoleBinding`
objects in its own namespace only.

A `User` subject names a `MeshiUser`. A provider user's object exists
only after the person's first sign-in, so bind a new provider user by
`Group`, `Email` or `Subject` first; the API refuses a binding whose
`User` subject names no user (`422 unknown_user`). A first sign-in never
takes a name that a `User` subject already names: that binding was
written for someone else, and the new user gets the name with
`-<hash>` appended.

### Bindings when meshi has one namespace

While meshi's accounts, hosts and OS profiles are in one namespace, the
UI leaves namespaces out
([install](install.md#one-namespace-or-several)). The
binding dialog then offers no choice of namespaces: a binding made
there is for every namespace (`namespaces: ["*"]`). Such a binding
also covers namespaces added later: once accounts are in a second
namespace, the people it names hold the role there too.

To keep a role to some namespaces, name them in the binding: with
kubectl, through the API, or in the UI with `multiNamespace` on. A
binding that names namespaces keeps them, and the dialog shows them
when you edit it.

You can give only what you hold ([rule 1](#rules-for-changing-access)).
When you hold a role in some namespaces only, such as `operator` in
`default`, the dialog shows the namespaces for that role and starts a
new binding with those where you hold it.

### Rules for changing access

These hold for every change through the UI or the API:

1. **No grant beyond your own permissions.** To create or change a
   binding you need `access.manage`, and every permission of the
   binding's role in every namespace of the binding. A user-admin
   without `admin` cannot make anyone `admin`. Otherwise `403
   escalation`.
2. **No change to a binding that names you.** A binding whose subjects
   include your user, one of your groups, your email or your subject
   cannot be created, changed or deleted by you (`403 self_grant`).
   Another user-admin does it.
3. **The last user-admin stays.** A change that leaves no enabled user
   with `access.manage` is refused (`409 last_user_admin`). A
   configuration binding to a group, an email or a subject counts as
   present: the API cannot remove it. A `MeshiRoleBinding` to a group
   does not count, since who is in a group is known only at sign-in.
4. **`user-admin` applies to all namespaces.** Its bindings must have
   `namespaces: ["*"]`.
5. **No access through someone else's credentials.** A password reset
   or two-factor reset needs every permission the target user holds; a
   new local user needs every permission that existing bindings already
   give that name. Otherwise `403 escalation`.
6. **A second factor that is not old.** Who can prove one is asked for it
   again before these changes
   ([asking again](#asking-again-for-the-second-factor)). Otherwise `403
   second_factor_required`.
7. Every change is an audit event (`binding.created`,
   `binding.updated`, `binding.deleted`, `user.*`) with the person, the
   binding before and after, and the reason when one is asked for.

Bindings written with kubectl skip these checks. meshi records them as
`auth.external-change` with the field manager that wrote them, and the
UI shows their source as kubectl. Write access to `MeshiRoleBinding`
objects in `meshi-system` therefore equals full control of meshi's
access.

### Rights in meshi's namespace

With sessions on, the chart makes three ClusterRoles to bind with a
RoleBinding in `meshi-system`:

| ClusterRole | Gives |
|---|---|
| `meshi-auth-admin` | every verb on users, bindings and sessions; `get` and `delete` on the Secrets `meshi-auth-keyring` and `meshi-auth-bootstrap` |
| `meshi-auth-viewer` | `get`, `list`, `watch` on users and bindings |
| `meshi-auth-binding-editor` | bindings only; this equals full control of meshi's access |

Reading a reset's temporary password (`meshi-auth-resets-<uid>`) needs
`get` on Secrets in `meshi-system`, which is wider; prefer the API's
password reset. Rights to read Secrets, exec into meshi's pods or change
its Deployment in `meshi-system` equal reading every secret there.

Without Kubernetes there are no such rights: whoever can run meshi's
commands as the user who runs meshi can do all of this
([Security](security.md#meshis-database)).

## Sessions

| Setting | Default | Range | What it does |
|---|---|---|---|
| `sessions.idleTimeout` | `15m` | `1m`–`8h` | sign out after this long without activity |
| `sessions.absoluteTimeout` | `8h` | `15m`–`24h` | sign out this long after signing in, active or not |
| `sessions.maxPerUser` | `5` | 1–50 | sessions per user; a new one ends the oldest |
| `sessions.keyRotationInterval` | `720h` | `24h`–`8760h` | a new signing key this often; sessions go on across it |
| `sessions.codeValidFor` | `15m` | `15m`–`1h` | a second factor counts this long before meshi [asks for it again](#asking-again-for-the-second-factor) |

(In the values they are under `api.auth.sessions`.)

- **Activity** is a change (`POST`, `PUT`, `PATCH`, `DELETE`) or
  `POST /api/v1/session/activity`, which the UI sends at most every 30
  seconds while someone uses the keyboard, mouse or touch. Reads in the
  background, the event stream and `POST /api/v1/session/factor` are not
  activity: a tab nobody looks at ends after the idle limit. Activity in
  one tab counts for every tab of the same browser.
- **The idle warning.** Two minutes before the idle limit the UI asks:
  "meshi signs you out after 15 minutes without activity." **Stay
  signed in** keeps the session. When the time is up, the sign-in page
  says "You were signed out after 15 minutes without activity."
- **Your sessions.** The user menu lists where you are signed in, with
  address and times, and **End** ends one of them. **Sign out** ends the
  current one.
- **Sign out everywhere.** A user-admin ends every session of a user
  under **Administration → Users → Sign out everywhere…** (with a
  reason), or one session under **Administration → Sessions**. The
  person can sign in again; to keep them out, disable the user.
- **Shared tokens in the UI.** A token exchanged for a session is one
  session among others, with the same limits; at most 50 per token
  role. When the token file changes, its sessions end.
- **Several replicas.** Sessions live in `MeshiSession` objects, so a
  session made on one replica works on every other, and a sign-out ends
  it on all of them.

A session ends at its limits, at sign-out, when a user-admin ends it,
and when its user changes:

| `session_ended` reason | Why |
|---|---|
| `idle`, `absolute` | a limit passed |
| `signed_out` | the person signed out |
| `revoked` | someone ended it |
| `evicted` | the user signed in once more than `maxPerUser` allows |
| `replaced` | a new sign-in in the same browser |
| `user_disabled`, `user_deleted` | the user was disabled or deleted |
| `credentials_changed` | the password or two-factor authentication changed or was reset |
| `mfa_required` | the session of a local user began without a second factor, and `local.mfa.required` asks for one now |
| `token_rotated` | the shared token of a token session changed |
| `key_retired` | its signing key left the keyring |

An ended session opens nothing from that moment on. The record of one that
ended with `credentials_changed` or `mfa_required` stays for about five
minutes more, so that a page which is still open can say why;
**Administration → Sessions** and the user's own list leave it out.
The other records go at once or within a minute. A request with the cookie of
a session without a record is answered with `revoked`, whatever ended the
session; `session.ended` in the audit log has the reason.

meshi's limits end meshi's session. A provider user then signs in again
at the provider, which may answer at once from its own session without
asking for anything. To make signing in again ask the person, set
`maxAuthAge` on the provider (for example `15m`; meshi sends `max_age`
and checks `auth_time`), or `extraAuthParams: {prompt: login}`. GitHub
supports neither; its sessions follow GitHub's own settings. NOTES
names the providers without `maxAuthAge`.

When the secret store does not answer (the keyring cannot be read), a
replica that already holds the keyring goes on serving sessions. A
replica that never read it answers `503 auth_unavailable`, never `401`:
the UI keeps the session, shows "meshi cannot check sign-ins right
now; retrying" and tries again. Shared tokens work throughout.

### Asking again for the second factor

Whoever gets hold of an open session, or copies its cookie, could
otherwise make a second administrator with an app of their own, and stay.
So being signed in is not enough for what lets somebody in or gives
somebody a right:

- making or changing a role binding, also when the change takes something
  away,
- making a user, enabling a disabled one and reactivating an inactive
  one,
- resetting a user's password or second factor,
- deleting a person of a provider who is disabled or inactive: after that
  the provider can sign them in again, as somebody new.

meshi then wants a second factor that was shown to it at most
`sessions.codeValidFor` ago, 15 minutes by default. Deleting a binding or
anybody else, disabling, unlocking and signing somebody out never ask, so
that nobody looks for a phone while they stop somebody.

| Who | What meshi asks for |
|---|---|
| A local user with an app | a code of the app. The one of the sign-in counts too, so nobody types two in a row |
| A person of a provider with `maxAuthAge` that told meshi of a second factor at the sign-in | another sign-in there. It opens in a new tab, and the page they came from goes on by itself. The sign-in they came with counts too, for the first 15 minutes |
| A local user without an app; people of GitHub, of Google, of a provider without `maxAuthAge`, or of one that told of no second factor | nothing: they go on as before, since meshi has nothing to ask them for. While meshi gives [terminals](#terminals-on-hosts), these changes are refused to them |
| A person who showed a second factor at a provider that is not in `auth.yaml` any more | another sign-in, in another way. Until then these changes are refused, as there is nobody left to ask |
| A shared token | it cannot make these changes at all |

The question comes when the change is sent, in a dialog above it: what was
typed stays, and after the answer the change goes through. **Cancel**
changes nothing.

- **The proof belongs to this session and to this browser.** The page keeps
  it in its memory and gives it to the other tabs of meshi that are open;
  it is in no cookie and no storage. So a page that is loaded anew, with no
  other tab open, asks again.
- **A code counts once**, as at the sign-in. For one that was used already,
  perhaps at the sign-in a moment ago, the dialog says "This code was used
  already. Wait for the next one.", and it does not count toward the
  [lockout](#lockout-and-throttles). A wrong code does.
- **A session gets as many wrong codes as lock an account**
  (`lockout.attempts`, 10). After that meshi takes no code in it any more,
  also when somebody has unlocked the account: sign in again. Everything
  else goes on in that session, and other sessions of the person too.
- **While the account is locked** meshi takes no code here either. What was
  proved before goes on until its time is over: whoever types wrong
  passwords for somebody's name does not stop their work.
- **A recovery code does not count here.** Without the phone, sign in with
  a recovery code and [set up a new app](#two-factor-authentication); the
  first code of the new app counts.
- **A change of the password or of the app** ends what was proved before.
  The first code of a new app counts; after **Change password** meshi asks
  at the next of these changes.

To have the people of a provider asked too, set `maxAuthAge`, and have the
provider say in `amr` that it asked for a second factor (`requireMFA`
refuses who comes without one), or in `acr` with one of the values of
`requireACR`. Without `maxAuthAge` a provider may answer from its own
session without asking for anything, and that proves nothing. The page
fetches its proof by itself in the first minute after the sign-in; later
meshi gives none for that sign-in.

**With `maxAuthAge` the provider may still answer without asking**, from a
sign-in there that is at most `maxAuthAge` old. So a change can rest on a
second factor that was shown to the provider `maxAuthAge` plus
`sessions.codeValidFor` ago: with `15m` and `15m` half an hour, with `12h`
half a day, and then **Sign in again** may be one click. Write `15m`. When
`maxAuthAge` is the longer one of the two, meshi says so in its log at the
start and whenever the file changes (`WARNING: the maxAuthAge of an identity
provider is longer than sessions.codeValidFor`). While meshi gives
[terminals](#terminals-on-hosts), such an answer proves nothing to it: the
people of that provider are refused these changes, as those whom it cannot ask.

When the provider shows no second factor at the new sign-in, the page goes
on all the same: that person has nothing that meshi can check any more, and
is treated as everybody without. `requireMFA` refuses such a sign-in.

The audit log has the person, the session and what for with each proof
(`auth.mfa.success`, `auth.mfa.failure`), and a change that was refused for
want of one as `access.denied` with the reason `second_factor_required`.

A script that signs in as a local user with an app, and makes these
changes with the session's cookie, sends the proof along
([API](api.md#a-second-factor-again)). Nothing changes for scripts with a
bearer token.

**Going back to an older meshi:** one that does not know
`sessions.codeValidFor` refuses the whole `auth.yaml` when it is in it, and
then takes shared tokens only. Take the setting out of a file of your own
first, and with the chart go back to the older chart, not only to the older
image: the chart always writes the setting. The same holds for `terminal`,
below.

### Terminals on hosts

meshi can give people a terminal on a server, a shell in their session. It is
off until you turn it on:

| Setting | Default | Range | What it does |
|---|---|---|---|
| `terminal.enabled` | `false` | | whoever holds `hosts.shell` (the role `admin`) may open a terminal on a host of their namespaces |
| `terminal.maxDuration` | `1h` | `5m`–`24h` | a terminal ends after this long, unless the person proves their second factor again; and with their session in any case |
| `terminal.idleTimeout` | as `sessions.idleTimeout` | `1m`–`8h` | a terminal ends after this long without a key. What the server shows does not count |

(In the values they are under `api.auth.terminal`.) meshi reads a change of the
file within 10 seconds. Several meshis on one PostgreSQL database each read their own
file: [write the same into all](install.md#terminals-on-hosts). The settings do
nothing without `publicURL`: only people
who signed in open terminals, never a shared token. [The UI](ui.md#a-terminal-on-the-server)
has a page for them.
[Security](security.md#the-terminal) says what a terminal takes, when it ends
and what it is worth to somebody else; [Installation](install.md#terminals-on-hosts)
how to turn them on, and what a proxy in front of meshi has to let through.

**Turning them on changes more than that.** Who may make an administrator can
make one who has a shell on every server. So while terminals are on, nobody
makes [the changes above](#asking-again-for-the-second-factor) whom meshi cannot
ask for a second factor:

- a local user without an app (`local.mfa.required: false`): they set one up
  under **Two-factor authentication** in the user menu;
- people of GitHub and Google;
- people of a provider without `maxAuthAge`, or with one that is longer than
  `sessions.codeValidFor`: write `maxAuthAge: 15m`;
- people whose provider told of no second factor at their sign-in.

They open no terminal either. Everything else they do as before. meshi's log
says it when it starts and when the file turns terminals on (`terminals on hosts
are on (terminal.enabled)`), and **Administration → Settings** says of each way
to sign in whom that is. Nobody is locked out by it: a role binding in
`auth.yaml` or in the chart's values, one written with `kubectl`, and
[meshi's commands](reference.md#commands) ask for no second factor ([nobody can
manage access](#nobody-can-manage-access)). Look before you turn terminals on
that one of your user-admins has an app, or signs in at a provider that meshi
can ask.

A setting of `terminal.idleTimeout` over `15m` is [below its
floor](#settings-below-their-floor) while terminals are on: the terminal then
keeps its session as long.

## Local users

Local users sign in with a name and a password, and a TOTP code from an
authenticator app. meshi keeps their hashes in Secrets in
`meshi-system`. Use them where there is no identity provider, and as
break-glass next to one; people who have a provider account are better
served by it, with its MFA and its offboarding.

```yaml
api:
  auth:
    publicURL: https://meshi.example.com
    local:
      enabled: true
```

A user-admin creates a user under **Administration → Users → New local
user** (or `POST /api/v1/users`): a name (a lower-case DNS label of at
most 63 characters), a display name and an email for contact. meshi
shows a temporary password of 20 characters once, valid for
`local.password.temporaryLifetime`. At the first sign-in the user
sets up two-factor authentication and chooses a password. Then give the
user a role: **Grant a role…** in the user's menu, or a binding with
`{kind: User, name: <name>}`.

### The password policy

| Setting (`api.auth.local.`) | Default | Range | Floor: WARNING when weaker | Source of the floor |
|---|---|---|---|---|
| `mfa.required` | `true` | | `true` | PCI DSS 8.4.1, 8.4.2 |
| `password.minLength` | `12` | 8–64 | 12 with MFA, 15 without | PCI DSS 8.3.6; NIST SP 800-63B-4 for a password that is the only factor |
| `password.maxLength` | `128` | 64–1024 | | |
| `password.composition` | `letters-and-digits` | `letters-and-digits`, `none` | `letters-and-digits` | PCI DSS 8.3.6 |
| `password.history` | `4` | 0–24 | 4 | PCI DSS 8.3.7 |
| `password.maxAge` | `0s` (never) | `0s`, or `24h`–`8760h` | `2160h` when MFA is not required | PCI DSS 8.3.9 |
| `password.temporaryLifetime` | `24h` | `1h`–`168h` | | |
| `lockout.attempts` | `10` | 1–100 | 10 | PCI DSS 8.3.4 |
| `lockout.duration` | `30m` | `1m`–`24h` | `30m` | PCI DSS 8.3.4 |
| `hash.algorithm` | `argon2id` | `argon2id`, `pbkdf2-sha256` | | |
| `users.inactiveAfter` (`api.auth.users.`) | `2160h` (90 days) | `0s`, or `168h`–`8760h` | `2160h` | PCI DSS 8.2.6 |

PCI DSS and NIST SP 800-63B-4 disagree on two points. PCI DSS asks for
letters and digits; NIST forbids composition rules. PCI DSS asks for
password changes every 90 days when the password is the only factor;
NIST forbids periodic changes. The defaults follow PCI DSS. To follow
NIST, set `password.composition: none` and keep `password.maxAge: 0s`;
meshi then logs one WARNING, for composition.

Whatever the settings:

- Passwords are taken as Unicode, in NFKC, with spaces, and never cut
  short.
- A list of the 100,000 most common passwords is refused, and so are
  passwords that contain the user name, a word of 4 or more characters
  of the display name or the email, or `meshi` (case ignored).
- There are no hints, no security questions, no SMS codes, and no
  default account or password.
- Hashes are Argon2id (m=19456 KiB, t=2, p=1). `hash.algorithm:
  pbkdf2-sha256` (PBKDF2-HMAC-SHA256, 600,000 iterations) is for
  installations that must use FIPS-approved algorithms; a stored hash
  of the other kind is replaced at the next sign-in.
- At most 4 hashes run at once per replica. A sign-in that waits more
  than 2 seconds for its turn gets `503` with `Retry-After: 2`.

Lowering `password.maxLength` refuses existing passwords that are
longer at sign-in, without checking them, until a reset.

### Two-factor authentication

- TOTP as in RFC 6238: 6 digits, 30-second steps, one step of clock
  drift either way. A code is accepted once, also across replicas.
- With `mfa.required` (the default) a user without TOTP sets it up at
  the next sign-in: the UI shows a QR code and the secret in groups of
  four, then asks for a code. Without it, a user can turn TOTP on under
  **Two-factor authentication** in the user menu.
- meshi asks for a code at the sign-in, and [again before a person lets
  somebody in or gives a right](#asking-again-for-the-second-factor).
- **When the clocks differ.** While an app is set up, a code that is right for
  a time up to 10 minutes away is not taken, and the page says how far the
  phone and meshi's machine are apart, and what time meshi has: `The code does
  not match now: it was right 4 minutes ago. If your app shows it at this
  moment, your phone and this server are about 4 minutes apart. The server has
  14:02:10 UTC.` When that is not the right time, meshi's machine has the wrong
  clock, and with Kubernetes the node that its pod runs on: set it by the
  network (`timedatectl` shows whether it is). A mistyped code can be right for
  another time by chance, about one in 25,000, so look at the clocks before you
  set one. At a sign-in, and when meshi asks again, a wrong code is only
  wrong: what is said there would help whoever is guessing. Somebody who is
  signed in and sets up a new app has 10 codes for it. After that they start
  again, with a new QR code.
- With the set-up come 10 recovery codes, shown once, like
  `3-7KQ2M-9TX4H-PDZ8W`. Each works once, in place of a code: **Use a
  recovery code** on the code step. With the password one of them is worth as
  much as the phone, since it can set up a new app: keep them apart from the
  password, on paper for example, where you find them without the phone and
  without the computer. New codes need the password and a
  TOTP code or a recovery code (user menu → **Two-factor
  authentication**).
- **The phone is lost.** Sign in with the password and a recovery code.
  Right after it meshi asks: "Phone lost? Set up a new app now". **Set up
  a new app** shows the QR code of a new secret, and the old app and the
  old recovery codes stop working once the new app gave its first code.
  So one recovery code is enough, also the last one. **Not now** leaves
  everything as it is. The offer holds for ten minutes and for this
  sign-in only, and then the first code of the new app has to come within
  ten minutes. The page says so, and when the time is over it says what is
  left: with another recovery code the account menu, and without one
  another administrator ([a locked-out
  administrator](#a-locked-out-administrator)) before the session ends.
- **A new phone, and the old app is still there**: user menu →
  **Two-factor authentication** → **Move to a new authenticator app**,
  with the password and a code. A recovery code does it too, and is used
  up at once, also when the set-up is not finished. Here too the first code
  of the new app has to come within ten minutes; after that nothing is
  changed, and it starts again.
- **Turned off and required again.** With `mfa.required: false` a user
  without TOTP signs in with the password alone. When `mfa.required` is
  turned on again, the sessions that began without a second factor end
  (`mfa_required`), and the next sign-in sets up the app. Sessions that
  began with a code go on, and so do those of provider users and of
  shared tokens.

#### Where the codes are

Google Authenticator does, and so does any other app for codes of this kind
(TOTP). What the app does with the secret is its matter, and decides who else
can have the codes:

- **Google Authenticator** can keep its codes in a Google Account. That is
  handy when the phone is lost, but whoever has that account has the codes.
  **Use Authenticator without an account** keeps them on the phone, and then
  the recovery codes are the way back.
- **A password manager** with both the password and the codes is one thing to
  steal, and no longer two.

### Signing in, and what a failure says

The steps are: name and password, the code (or its set-up), and a new
password when the current one is temporary or older than
`password.maxAge`. The code comes before the password change, so a
password reset that kept TOTP cannot skip it.

A failed sign-in never says which factor was wrong, or whether the name
exists. With `mfa.required: true` a wrong password, an unknown name and
a locked user all lead to the code step, and the code step then fails
with: "Sign-in failed. Check your user name, password and code. After
10 failed attempts an account is locked for 30 minutes." (with the
numbers of your settings). Each answer of the password step takes at
least 300 ms. "Your account is disabled." and the sentence for an
inactive user come only after every factor was right.

### Lockout and throttles

- A wrong password, code or recovery code counts as one failure in the
  user's status. At `lockout.attempts` failures the user is locked for
  `lockout.duration`; while locked, attempts are refused unchecked. The
  count goes back to 0 only after a complete sign-in.
- A lockout does not end the user's sessions.
- A user-admin unlocks early: **Unlock…** in the user's menu (with a
  reason), or `POST /api/v1/users/{name}/unlock`. A reset through
  Kubernetes, or with `meshi user reset-password`, also clears it.
- Per client address and replica: `throttle.failuresPerAddress` failed
  authentications (tokens, passwords, codes) in 10 minutes, then `429
  too_many_failures` with `Retry-After`. An IPv6 address counts with its
  /64, an IPv4 address alone, one in the well-known NAT64 prefix
  `64:ff9b::/96` as its IPv4 address; a network's own NAT64 prefix
  counts by /64. Requests with a working token or session are not
  throttled.
- Per user name, known or not: 1 password attempt a second.
- Anyone who knows a local user's name can keep that user locked, 10
  attempts every 30 minutes. That is the cost of the lockout PCI DSS
  8.3.4 asks for. The failures are in the audit log
  (`auth.login.failure`, `auth.lockout`) with the client address. Use
  provider users for people, whose lockout is the provider's.

### Resets

| Reset | By | Effect |
|---|---|---|
| **Reset password…** (`POST /api/v1/users/{name}/password-reset`) | a user-admin, not for themselves | a temporary password of 20 characters, shown once, valid for `temporaryLifetime`; TOTP stays unless **Also reset two-factor authentication** is chosen; every session of the user ends |
| **Reset two-factor…** (`POST /api/v1/users/{name}/mfa-reset`) | a user-admin, not for themselves | TOTP and recovery codes removed, and a temporary password in place of the old one, shown once; set-up at the next sign-in when MFA is required; every session of the user ends |
| The annotation `auth.meshi.zhurko.de/credential-reset` on the `MeshiUser` | anyone who may write `MeshiUser` objects in `meshi-system` | as a password reset; the temporary password goes into the Secret `meshi-auth-resets-<uid>`; with `"mfa":true` it removes TOTP and the recovery codes too; also clears a lockout, and lets an inactive user sign in again |
| `meshi user reset-password NAME --reason WHY`, without Kubernetes | whoever may run meshi's commands | as a password reset; prints the temporary password; with `--reset-mfa` it removes TOTP and the recovery codes too; also clears a lockout, and lets an inactive user sign in again |
| **Change password** in the user menu (`POST /api/v1/session/password`) | the user | needs the current password, and a code when TOTP is on; the user's other sessions end |

Every reset of the second factor gives a temporary password, whichever
way it is made. Without that, whoever knows the old password could sign
in before the user does, and set up an app of their own.

A user-admin resets nobody who holds a permission they lack (`403
escalation`): the temporary password would be a way to it. As long as
`local.bootstrap.username` names the first administrator, only somebody
who holds `user-admin` and `admin` in all namespaces resets this user,
also when a role was taken away from them: a meshi of v0.1.0-rc.5 or
older gives this user both roles all the same, beside this one during an
update or after going back to it.

Every reset by someone else needs a reason of 3 to 500 characters,
which the audit log records (`auth.password.reset`, `auth.mfa.reset`).
PCI DSS 8.3.3 asks that the person's identity is checked before a
reset: meshi cannot do that, so make it part of your process and put
the ticket in the reason. There is no reset by email.

A reset through Kubernetes, for when no user-admin can help:

```console
$ kubectl -n meshi-system annotate muser alice \
    auth.meshi.zhurko.de/credential-reset='{"id":"2026-12-12-1","mfa":true,"reason":"lost phone, ticket 123"}'
$ kubectl -n meshi-system get secret meshi-auth-resets-$(kubectl -n meshi-system get muser alice -o jsonpath='{.metadata.uid}') \
    -o jsonpath='{.data.password}' | base64 -d; echo
```

With `"mfa":true` the user also sets up a new app at the next sign-in;
without it the app stays. Both give a temporary password. meshi handles
each `id` once, removes the annotation and records the reset with the
field manager of the change; a new reset needs a new `id`. The
condition `CredentialReset` on the user says where the password is, or
why the annotation was refused. meshi deletes the reset Secret once the
user has chosen a password, or when the temporary password expires.

Without Kubernetes, the same with a command, which prints the temporary
password and records the reset with the name of the operating system's
user. It does nothing without `--reason`:

```console
$ meshi user reset-password alice --reset-mfa --reason "lost phone, ticket 123"
```

### User states

| State | Means | Sign-in |
|---|---|---|
| `Active` | | allowed |
| `Locked` | a lockout runs | refused, with the same answer as a wrong password |
| `Disabled` | `spec.disabled: true` | refused (`user_disabled`); sessions end at once |
| `Inactive` | no sign-in for `users.inactiveAfter`, from the last sign-in or the creation | refused (`user_inactive`) until a user-admin reactivates the user (**Reactivate…**), or a reset with the annotation or with `meshi user reset-password` does; without Kubernetes also `meshi user enable` |
| `PendingPasswordChange` | a temporary password is set | password, code, then a new password |
| `NoCredentials` | a local user without a password: made with kubectl, or its password went with [a lost key](install.md#when-the-key-is-lost) of the database | refused until a reset |

Provider users become inactive the same way.

**The last person who can manage access never becomes inactive**, since
nobody could reactivate them. meshi counts who has the permission
`access.manage` in all namespaces as a sign-in counts it: by the bindings
of the user, of their email and subject, and of the groups of their last
sign-in; and only people who could sign in, so nobody who is disabled,
deleted, without a password, or of a provider that is not configured any
more. When the time is up for all of them, the one who signed in last
stays active, and the others are inactive. meshi's log then says that the
user "stays active: nobody else can manage access". Of a person whose last
sign-in was before the update to this version meshi does not know the
groups: they count as somebody who can, when a group of their provider
can.

Local users carry the finalizer `auth.meshi.zhurko.de/credentials`:
meshi deletes the user's Secret before the object goes.

## The first administrator

Somebody has to hold `user-admin` before anyone can grant roles in the
UI. The shared tokens cannot. Two ways, both in the values:

**A configuration binding** to people at your identity provider (the
recommended way). The binding names a group, or a person, and gives
`user-admin`; a second binding gives the same people `admin`:

```yaml
api:
  auth:
    publicURL: https://meshi.example.com
    identityProviders:
      - id: corp
        displayName: Example Corp
        entra:
          tenantID: 5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d
        clientID: 6731de76-14a6-49ae-97bc-6eba6914391e
        clientSecretRef: {name: meshi-idp-corp, key: client-secret}
    roleBindings:
      - name: platform-admins
        role: user-admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: corp, name: 0b6f3c1e-5d43-4c2c-9a3e-0c0f4c5e2a11}
      - name: platform-operators
        role: admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: corp, name: 0b6f3c1e-5d43-4c2c-9a3e-0c0f4c5e2a11}
```

Each provider's section below has its own first binding.

**A local bootstrap user**: a new release of the chart has one, `admin`;
otherwise `api.auth.local.bootstrap.username: admin`
with `api.auth.local.enabled: true`. On a fresh installation (no local
user exists, and no binding gives `access.manage`) meshi creates the
user `admin` and writes a one-time password of 20 characters into the
Secret `meshi-auth-bootstrap` (keys `username`, `password`, `expiresAt`,
`uid`), valid for 24 hours:

```console
$ kubectl -n meshi-system get secret meshi-auth-bootstrap -o jsonpath='{.data.password}' | base64 -d; echo
```

Without Kubernetes a new meshi makes the user `admin` in the same way, and
with an `auth.yaml` the one whom `local.bootstrap.username` names. This
prints the password:

```console
$ meshi user initial-password
```

- Together with the user meshi makes two role bindings for them:
  `first-administrator-user-admin` and `first-administrator-admin`, which
  give `user-admin` and `admin` in all namespaces. They are bindings like
  all others: **Administration → Role bindings** shows them, and another
  user-admin can change or delete them. meshi makes them once. A role that
  somebody took away does not come back with a restart or an update.
- At the first sign-in `admin` sets up TOTP and chooses a password.
  meshi then deletes the Secret. An unused password expires after 24
  hours, and meshi deletes the Secret then too; see
  [Lost bootstrap password](#lost-bootstrap-password).
- **meshi ends in the middle of making the user**, as when the power goes:
  the next start makes the user anew, with another password. Until then
  nobody can sign in with the half-made one, and nobody can change it.
- When the user is deleted, meshi deletes the two bindings with them, so
  that a user made later under the same name gets nothing. Bindings that
  somebody else made for that name stay.

What the name in the file does afterwards:

| What you do | What happens |
|---|---|
| leave it | nothing. The user has bindings of their own, and a second administrator is no reason for a WARNING |
| remove it | nothing: the user and their roles stay |
| write another name | nothing: the user and their roles stay, and no second user is made, since the installation is not fresh any more. meshi logs a WARNING that says so. To rename the administrator, make a new local user in the UI, give them the roles, and delete the old one |
| write the name of a user that somebody else made | that user gets no role from it, and meshi logs a WARNING |

### An administrator that an older meshi made

Up to v0.1.0-rc.5 the rights of this user hung on the name in the file:
they were gone when it changed. The first start of a newer meshi that
finds the user under that name makes the two bindings, and from then on
the name does not matter. So **update first, let meshi start once, and
change the file after that**. A name that was changed or removed in the
same step as the update gives the user nothing, as before: put the old
name back, start meshi, and change it then. It is the same with a backup
that an older meshi wrote: the name has to be in the file at the first
start with it.

Going back to such an older meshi works: it knows the two bindings as
those of everybody else. While the name is in the file it gives the user
both roles again, also those that somebody took away: remove
`local.bootstrap` from the file before you go back, when that matters.

## Identity providers

meshi is the OAuth client: the browser holds only meshi's cookie, and no
provider token reaches JavaScript. Every provider uses the authorization
code flow with PKCE (S256), `state` and `nonce`. meshi keeps no
provider token: GitHub's is revoked after the sign-in, the others are
dropped.

Each provider needs:

1. **An application at the provider**, with the redirect URI
   `<publicURL>/auth/callback/<id>`, where `<id>` is the provider's `id`
   in the values (`https://meshi.example.com/auth/callback/corp`).
2. **Its client secret in a Secret** in `meshi-system`:

   ```console
   $ kubectl -n meshi-system create secret generic meshi-idp-corp --from-literal=client-secret='<client secret>'
   ```

   Without Kubernetes a command writes it, from a file or a pipe, so
   that it is in no list of processes and no history of a shell:

   ```console
   $ meshi secret set meshi-idp-corp client-secret < client-secret.txt
   ```

   meshi reads it at start and every 5 minutes. When the secret store
   does not answer, the last value stays in use; when the Secret is
   gone, the provider is not ready. A Secret with meshi's account label
   or its `system-secret` label is refused.
3. **An entry in `api.auth.identityProviders`** with `id` (a lower-case
   DNS label of at most 32 characters), `displayName` (the button says
   "Sign in with <displayName>"), exactly one preset, `clientID` and
   `clientSecretRef`.
4. **A restriction**, so that not everyone with an account there can
   sign in: Google `domains`, GitHub `organizations`, the Entra
   `tenantID`, GitLab `groups` on gitlab.com, and `allowedGroups`,
   `allowedEmailDomains` or `restrictedByProvider: true` for Okta,
   Keycloak and generic OIDC. The chart and meshi refuse a provider
   without one.
5. **A binding that names the people.** A provider user gets no
   `MeshiUser` and no session unless a binding matches them; the
   sign-in then ends with `no_access`, and nothing is written.

Settings every preset has:

| Field | What it does |
|---|---|
| `clientSecretExpires` | the date (`YYYY-MM-DD`) the client secret expires; the UI warns 30 days before, and `meshi_auth_provider_client_secret_expiry_timestamp_seconds` lets an alert do the same |
| `maxAuthAge` | sends `max_age` and refuses a sign-in whose `auth_time` is older (`auth_too_old`); refused for GitHub. With it, and a second factor in `amr` or a value of `requireACR`, a sign-in counts when meshi [asks again](#asking-again-for-the-second-factor); so keep it at `15m` |
| `requireMFA` | refuses a sign-in whose `amr` does not show two factors (`mfa_required`); refused for Google and GitHub |
| `requireACR` | refuses a sign-in whose `acr` is not one of these values (`mfa_required`); refused for GitHub |
| `logout` | `local` (default) ends meshi's session; `provider` also sends the browser to the provider's logout page, with `<publicURL>/` to come back to; refused for Google and GitHub |
| `extraScopes` | scopes to ask for besides the preset's |
| `extraAuthParams` | parameters of the authorization request, such as `prompt`, `login_hint` or `domain_hint`; the ones meshi sets itself are refused |
| `caConfigMap` | `{name, key}` of a ConfigMap in `meshi-system` with the CA bundle of a provider with a private CA |

`logout: provider` is a convenience, not a control: meshi keeps no ID
token, so it sends no `id_token_hint`, and the provider may ask the
person to confirm, or keep its own session. meshi's session has ended
either way. Register `<publicURL>/` as the post-logout redirect URI
where the provider asks for one.

`requireMFA` counts `mfa` in `amr`, or values of two kinds of factor
(`pwd` with `otp`, for example); `otp` or `hwk` alone is one factor.
Before you turn it on, run a test sign-in and look at the `amr` the
provider sends.

### A provider alone

Local users stay on in a release that started with them, or went over to
them with `api.auth.signIn: two-factor`: `api.auth.local.enabled: false`
changes nothing there, as the chart [keeps the
choice](helm.md#how-people-sign-in). To let people in through the provider
only, once it works and a binding gives somebody of it `user-admin`:

```yaml
api:
  auth:
    signIn: token          # no local users of the chart's
    tokens:
      enabled: false       # and no shared tokens
    publicURL: https://meshi.example.com
    identityProviders: []  # yours
    roleBindings: []       # one of them gives user-admin to a group of it
```

`token` is the way without the chart's own sign-in for people: what
`publicURL`, `identityProviders` and `tokens` say holds then. The local users
stay as objects and cannot sign in. When the provider is down nobody can,
until you [turn the tokens on](#the-identity-provider-is-down).

### What meshi checks

At every sign-in meshi checks the ID token's signature, issuer,
audience, expiry, `nonce` and `azp`, the preset's own claims (Google's
`hd`, Entra's `tid`), `auth_time` with `maxAuthAge`, `amr` or `acr`
with `requireMFA` or `requireACR`, the restrictions, and then the user's
bindings and state. The issuer is compared exactly. When the provider
sends `iss` with its answer (RFC 9207), it must be the provider's. When
meshi reads userinfo, its `sub` must be the ID token's; a signed
userinfo answer that holds `iss` must hold the issuer, and one that
holds `aud` must name meshi's client ID.

Strings from providers are compared in Unicode NFKC; emails and domains
without case. An email counts only when the provider says it is
verified (`email_verified`).

### Test sign-in

A user-admin checks a provider without granting anything:

1. **Administration → Identity providers**, the provider, **Test
   sign-in**. A new tab opens the provider.
2. Sign in there as the person to check.
3. meshi runs every check, but creates no user and no session, and the
   tab comes back to the provider's page with the result: the subject,
   display name, email and whether it is verified, the groups (the
   first 100), the MFA claims, each restriction and whether it passed,
   the bindings that would match and what they give, and warnings.
4. **Grant a role…** fills in a binding with the person's `Subject` or
   one of the groups. Nothing is granted until you save it.

The page also shows whether the provider is ready, and why not, the
callback URL to register, the restrictions and the client secret's
expiry. A test sign-in is recorded as `auth.provider.tested`. With an
`http` publicURL it works at `publicURL` only, and not under the other
names of the machine: the page says so, with a link.

### Users made at sign-in

At a person's first sign-in that a binding allows, meshi creates a
`MeshiUser` named `<id>-<user name>`, lower-case: `github-octocat`,
`corp-bob-example-com`. When that name is taken, or a `User` subject of
a binding names it, 4 (then 8) hex digits of a hash of the subject are
appended: `github-octocat-1a2b`. The name is a label, not proof of who
the person is: it comes from a claim the person may control. **Grant a
role…** on the Users page therefore binds a provider user by `Subject`.
The person is `user:<name>` in the audit log and in `requestedBy` of
their host operations.

When an `Email` binding created the user, the email is pinned to the
first subject. Another account of the same provider with the same
verified email then gets `identity_conflict`; a user-admin either
deletes the old user or binds by `Subject`.

### Network and private CAs

- meshi reaches providers over HTTPS: discovery, keys, the token and
  userinfo endpoints, GitHub's API. It uses `HTTPS_PROXY` and
  `NO_PROXY` from its environment (the chart's `extraEnv`).
- With `networkPolicy.egress.enabled`, add a rule for the providers'
  addresses on port 443 to `networkPolicy.egress.extraRules`, or keep
  them in `networkPolicy.egress.to`.
- A provider with a private CA: put the bundle into a ConfigMap in
  `meshi-system` and name it in `caConfigMap`. The chart mounts it and
  sets `caFile` in `auth.yaml`.
- A provider that is not ready shows its button as "Unavailable right
  now", and `meshi_auth_provider_ready{provider}` is 0. The other
  methods keep working, and meshi tries again (every second at first,
  then up to every 5 minutes). It reads the discovery document again
  every 24 hours.

### Google

Google Workspace, through Google's OpenID Connect. Accounts outside a
Workspace organization have no `hd` claim and are refused. Google sends
no groups, so bindings name people (`Email` or `Subject`).

1. In the Google Cloud console, choose a project of your Workspace
   organization and open **Google Auth Platform**.
2. Under **Branding**, give the app a name and a support email. Under
   **Audience**, choose **Internal**: only accounts of your organization
   can sign in.
3. Under **Clients**, **Create client**, application type **Web
   application**, name `meshi`. Under **Authorized redirect URIs** add
   `https://meshi.example.com/auth/callback/google`. **Create**.
4. Copy the client ID and the client secret. Google shows the secret
   once.
5. Create the Secret:

   ```console
   $ kubectl -n meshi-system create secret generic meshi-idp-google --from-literal=client-secret='<client secret>'
   ```

   Without Kubernetes:
   `meshi secret set meshi-idp-google client-secret < client-secret.txt`.

```yaml
api:
  auth:
    publicURL: https://meshi.example.com
    identityProviders:
      - id: google
        displayName: Google
        google:
          domains: [example.com]
        clientID: 1234567890-abc.apps.googleusercontent.com
        clientSecretRef: {name: meshi-idp-google, key: client-secret}
        maxAuthAge: 15m
    roleBindings:
      - name: first-admins
        role: user-admin
        namespaces: ["*"]
        subjects:
          - {kind: Email, provider: google, name: alice@example.com}
      - name: platform
        role: admin
        namespaces: ["*"]
        subjects:
          - {kind: Email, provider: google, name: alice@example.com}
```

- `domains` are checked against the ID token's `hd` claim, the
  Workspace organization's primary domain. A user of a secondary domain
  may carry the primary one; the test sign-in shows it. meshi sends
  `hd` to Google only as a hint, and only with one domain.
- `requireMFA` is refused: Google's ID tokens carry no MFA claim.
  Require 2-Step Verification in the Workspace admin console.
- The user name is the email, so the user above is
  `google-alice-example-com`.

### GitHub

An OAuth App owned by your organization (not a GitHub App). meshi asks
for the scope `read:org`: it checks that the person is an active member
of an organization in `organizations`, and reads their teams when
`teams` is set or a binding names a team.

1. In the organization's **Settings → Developer settings → OAuth Apps**,
   register a new OAuth App.
2. **Homepage URL** `https://meshi.example.com`, **Authorization
   callback URL** `https://meshi.example.com/auth/callback/github`.
   Register the full callback URL, not the host alone: GitHub accepts
   any path below the URL you register.
3. Leave **Enable Device Flow** off. Copy the client ID, then
   **Generate a new client secret** and copy it.
4. If the organization restricts OAuth Apps (**Settings → Third-party
   Access → OAuth app policy**), an owner approves meshi's app. An
   organization that enforces SAML single sign-on asks each person to
   authorize the app for it.
5. Create the Secret:

   ```console
   $ kubectl -n meshi-system create secret generic meshi-idp-github --from-literal=client-secret='<client secret>'
   ```

   Without Kubernetes:
   `meshi secret set meshi-idp-github client-secret < client-secret.txt`.

```yaml
api:
  auth:
    publicURL: https://meshi.example.com
    identityProviders:
      - id: github
        displayName: GitHub
        github:
          organizations: [example]
          teams: [example/platform, example/team-a]
        clientID: Ov23li0123456789abcd
        clientSecretRef: {name: meshi-idp-github, key: client-secret}
    roleBindings:
      - name: platform-admins
        role: user-admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: github, name: example/platform}
      - name: platform
        role: admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: github, name: example/platform}
      - name: team-a
        role: operator
        namespaces: [team-a]
        subjects:
          - {kind: Group, provider: github, name: example/team-a}
```

- Groups are `example` for an active member of the organization and
  `example/platform` for a member of the team `platform`, compared
  without case. With `teams`, a person must be in one of them.
- The subject is the numeric user ID; the user name is the login
  (`github-octocat`).
- The email is for display only, so `Email` bindings are refused. With
  `extraScopes: [user:email]` meshi shows the primary verified email.
- `requireMFA`, `requireACR` and `maxAuthAge` are refused: GitHub sends
  no such claims. Require two-factor authentication in the
  organization's settings.
- An organization that has not approved the app, or whose SAML single
  sign-on the person has not authorized, ends the sign-in with
  `restricted`; the test sign-in says which.
- Organization and team names on github.com are in a namespace everyone
  shares: after a rename, someone else may take the old name. Change
  `organizations`, `teams` and the bindings in the same change as a
  rename.
- GitHub Enterprise Server: `url: https://github.example.com` (the API
  is `<url>/api/v3`). GHE.com: `url: https://example.ghe.com`, and the
  API `https://api.example.ghe.com` follows from it.

### Microsoft Entra ID

An app registration in your tenant, single tenant. The subject is
`<tid>/<oid>`: the user's object ID in the tenant, which does not
change.

1. In the Microsoft Entra admin center, **Entra ID → App registrations
   → New registration**. Name `meshi`; **Supported account types**
   **Accounts in this organizational directory only (Single tenant)**;
   **Redirect URI** platform **Web**,
   `https://meshi.example.com/auth/callback/corp`. **Register**.
2. On **Overview**, copy the **Application (client) ID** (`clientID`)
   and the **Directory (tenant) ID** (`tenantID`).
3. **Certificates & secrets → Client secrets → New client secret**.
   Copy its **Value** (not the Secret ID); Entra shows it once. Note
   the expiry for `clientSecretExpires`.
4. Groups: **Token configuration → Add groups claim**, **Security
   groups** or **Groups assigned to the application**, and **Group ID**
   for the ID token. Or app roles: **App roles → Create app role**
   (allowed member types Users/Groups, a value such as `meshi-admin`),
   and `groupsFrom: roles`.
5. In **Enterprise applications → meshi → Properties**, set
   **Assignment required?** to **Yes**, and under **Users and groups**
   assign the people and groups (with their app role) who may sign in.
   This also keeps out guests of the tenant who were not assigned.
6. Create the Secret:

   ```console
   $ kubectl -n meshi-system create secret generic meshi-idp-corp --from-literal=client-secret='<client secret>'
   ```

   Without Kubernetes:
   `meshi secret set meshi-idp-corp client-secret < client-secret.txt`.

```yaml
api:
  auth:
    publicURL: https://meshi.example.com
    identityProviders:
      - id: corp
        displayName: Example Corp
        entra:
          tenantID: 5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d
          groupsFrom: both
        clientID: 6731de76-14a6-49ae-97bc-6eba6914391e
        clientSecretRef: {name: meshi-idp-corp, key: client-secret}
        clientSecretExpires: "2027-06-30"
        requireMFA: true  # leave it out until a test sign-in shows amr
        maxAuthAge: 15m
    roleBindings:
      - name: platform-admins
        role: user-admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: corp, name: 0b6f3c1e-5d43-4c2c-9a3e-0c0f4c5e2a11}
      - name: platform
        role: admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: corp, name: 0b6f3c1e-5d43-4c2c-9a3e-0c0f4c5e2a11}
          - {kind: Group, provider: corp, name: "role:meshi-admin"}
```

- A group is its object ID; an app role is `role:<value>` with
  `groupsFrom: roles` or `both`. `groupsFrom` defaults to `groups`.
  `allowedGroups` restricts sign-in to members of some groups.
- `tenantID` must be your tenant's GUID: `common`, `organizations`,
  `consumers` and the tenant of personal Microsoft accounts are
  refused.
- Past 200 groups Entra sends a marker in place of `groups`. meshi does
  not call Microsoft Graph: with `groupsFrom: groups` or `both` the
  sign-in ends with `too_many_groups`. Send only the groups assigned to
  the application, or use app roles (`groupsFrom: roles`, where the
  marker is ignored).
- `preferred_username` and `email` can be changed by users or
  administrators, so meshi shows them and never binds on them: `Email`
  bindings are refused for Entra ID.
- MFA belongs in Conditional Access. Whether Entra's ID tokens carry
  `amr` depends on the tenant, and `requireMFA` refuses everybody whose
  token has none. So begin without it, run a test sign-in, and set it once
  `amr` shows two factors.
- Client secrets expire (at most 24 months). Set `clientSecretExpires`
  and alert on
  `meshi_auth_provider_client_secret_expiry_timestamp_seconds`.
- With `logout: provider`, add `https://meshi.example.com/` as a second
  redirect URI of the platform **Web**.
- `cloud: usgov` uses `login.microsoftonline.us`; `cloud: china` uses
  `login.chinacloudapi.cn`, which has not been tried against a tenant
  there.

### GitLab

gitlab.com or a self-managed GitLab. Groups are full paths
(`platform/infra`), read from userinfo.

1. Create an application:
   - for a group on gitlab.com: the group's **Settings →
     Applications**;
   - on a self-managed GitLab: **Admin → Applications** for the whole
     instance, or a group's **Settings → Applications**.
2. **Name** `meshi`, **Redirect URI**
   `https://meshi.example.com/auth/callback/gitlab`, **Confidential**
   on, scopes `openid`, `profile` and `email`. **Save application**.
3. Copy the **Application ID** and the **Secret**; GitLab shows the
   secret once.
4. Create the Secret:

   ```console
   $ kubectl -n meshi-system create secret generic meshi-idp-gitlab --from-literal=client-secret='<client secret>'
   ```

   Without Kubernetes:
   `meshi secret set meshi-idp-gitlab client-secret < client-secret.txt`.

```yaml
api:
  auth:
    publicURL: https://meshi.example.com
    identityProviders:
      - id: gitlab
        displayName: GitLab
        gitlab:
          url: https://gitlab.example.com
          groups: [platform]
        clientID: 4f1c0a9b8e7d6c5b4a3f2e1d0c9b8a7f6e5d4c3b2a1f0e9d8c7b6a5f4e3d2c1b
        clientSecretRef: {name: meshi-idp-gitlab, key: client-secret}
        maxAuthAge: 15m
    roleBindings:
      - name: platform-admins
        role: user-admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: gitlab, name: platform/admins}
      - name: platform
        role: admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: gitlab, name: platform}
```

- Leave `url` out for gitlab.com. There `groups` is required: anyone
  can have a gitlab.com account. On a self-managed GitLab it is
  optional.
- `groupsFrom: idToken` reads `groups_direct` from the ID token, the
  groups the person is a direct member of, instead of userinfo.
- The user name is the GitLab username (`nickname`); `Email` bindings
  work, as GitLab verifies emails.
- Group names on gitlab.com are shared by everyone, as on github.com:
  change the values in the same change as a rename.

### Okta

An OIDC web application, and a groups claim on Okta's custom
authorization server `default` (`authorizationServer: default`, the
default of the preset). meshi asks for the scopes `openid`, `profile`,
`email` and `groups`.

1. In the Okta Admin Console, **Applications → Applications → Create
   App Integration**, sign-in method **OIDC - OpenID Connect**,
   application type **Web Application**.
2. **Sign-in redirect URIs** `https://meshi.example.com/auth/callback/okta`;
   **Sign-out redirect URIs** `https://meshi.example.com/` (for
   `logout: provider`). Grant type **Authorization Code**.
3. Under **Assignments**, limit access to the groups that may use
   meshi. **Save**, and copy the **Client ID** and the **Client
   secret**.
4. **Security → API → Authorization Servers → default**:
   - **Scopes → Add Scope**, name `groups`. A custom authorization server
     has no `groups` scope of its own, and refuses a request that asks
     for one it does not know.
   - **Claims → Add Claim**, name `groups`, include in token type **ID
     Token**, **Always**, value type **Groups**, filter **Matches
     regex** `.*` (or **Starts with** `meshi-` to send fewer).
   - **Access Policies**: a policy that covers meshi's application, with
     a rule that allows the authorization code grant.
5. Create the Secret:

   ```console
   $ kubectl -n meshi-system create secret generic meshi-idp-okta --from-literal=client-secret='<client secret>'
   ```

   Without Kubernetes:
   `meshi secret set meshi-idp-okta client-secret < client-secret.txt`.

```yaml
api:
  auth:
    publicURL: https://meshi.example.com
    identityProviders:
      - id: okta
        displayName: Okta
        okta:
          domain: example.okta.com
          authorizationServer: default
          restrictedByProvider: true
        clientID: 0oa1b2c3d4e5f6g7h8i9
        clientSecretRef: {name: meshi-idp-okta, key: client-secret}
        requireMFA: true
        maxAuthAge: 15m
    roleBindings:
      - name: platform-admins
        role: user-admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: okta, name: meshi-admins}
      - name: platform
        role: admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: okta, name: meshi-admins}
```

- `restrictedByProvider: true` says that Okta lets only the assigned
  people sign in to meshi (step 3). Or list `allowedGroups`.
- An Okta organization without custom authorization servers (they come
  with Okta's API Access Management) uses the org authorization server:
  `authorizationServer: ""`. There the `groups` scope exists, and the
  groups claim filter is in the application's **Sign On** tab.
- Okta sends `amr`, so `requireMFA` works once Okta's policy asks for two
  factors; check it with a test sign-in.

### Keycloak

A confidential client in a realm. meshi's issuer is
`<url>/realms/<realm>`.

1. In the admin console, choose the realm, **Clients → Create client**:
   client type **OpenID Connect**, **Client ID** `meshi`.
2. **Client authentication** on, **Standard flow** on, other flows off.
3. **Valid redirect URIs** `https://meshi.example.com/auth/callback/keycloak`,
   **Valid post logout redirect URIs** `https://meshi.example.com/`.
   **Save**.
4. On the **Credentials** tab, copy the **Client Secret**.
5. Groups: on the client's **Client scopes** tab, **meshi-dedicated →
   Configure a new mapper → Group Membership** (or **Add mapper → By
   configuration**), **Token Claim Name** `groups`, **Add to ID token**
   on. **Full group path** is on by default: groups then arrive as
   `/meshi-users` and `/parent/child`, and `allowedGroups` and bindings
   use the same form. Turn it off for plain names.
6. Create the Secret:

   ```console
   $ kubectl -n meshi-system create secret generic meshi-idp-keycloak --from-literal=client-secret='<client secret>'
   ```

   Without Kubernetes:
   `meshi secret set meshi-idp-keycloak client-secret < client-secret.txt`.

```yaml
api:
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
        caConfigMap: {name: sso-ca, key: ca.crt}
        requireMFA: true  # leave it out until a test sign-in shows amr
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

- `url` is Keycloak's address without `/realms`.
- `restrictedByProvider: true` in place of `allowedGroups` says that
  the realm or the client lets only people meant for meshi sign in.
- `caConfigMap` is for a Keycloak with a private CA; leave it out
  otherwise.
- `requireMFA` or `requireACR` follow the `amr` and `acr` your realm's
  authentication flows set. A realm that sets no `amr` has everybody
  refused by `requireMFA`: begin without it, run a test sign-in, and set it
  once `amr` shows two factors.
- Without `id_token_hint`, Keycloak asks the person to confirm a
  `logout: provider`.
- Keycloak also brokers SAML providers and federates LDAP. meshi then
  sees only Keycloak's tokens, so this preset covers those people too.

### Auth0

Auth0 uses the generic preset `oidc`. Its issuer ends with a slash.
Groups come from a claim that an Action sets.

1. In the Auth0 Dashboard, **Applications → Applications → Create
   Application**, type **Regular Web Applications**.
2. On **Settings**, copy **Domain**, **Client ID** and **Client
   Secret**. Set **Allowed Callback URLs** to
   `https://meshi.example.com/auth/callback/auth0` and **Allowed Logout
   URLs** to `https://meshi.example.com/`. **Save**.
3. Give people roles (**User Management → Roles**), and add a post-login
   Action that puts them into the ID token under a namespaced claim:

   ```js
   exports.onExecutePostLogin = async (event, api) => {
     api.idToken.setCustomClaim('https://meshi.example.com/groups', event.authorization?.roles ?? []);
   };
   ```

   Deploy it and add it to the post-login trigger (**Actions →
   Triggers → post-login**).
4. Create the Secret:

   ```console
   $ kubectl -n meshi-system create secret generic meshi-idp-auth0 --from-literal=client-secret='<client secret>'
   ```

   Without Kubernetes:
   `meshi secret set meshi-idp-auth0 client-secret < client-secret.txt`.

```yaml
api:
  auth:
    publicURL: https://meshi.example.com
    identityProviders:
      - id: auth0
        displayName: Auth0
        oidc:
          issuer: https://example.eu.auth0.com/
          groupsClaim: https://meshi.example.com/groups
          allowedGroups: [meshi]
          emailVerified: required
        clientID: abc123def456ghi789jkl012mno345pq
        clientSecretRef: {name: meshi-idp-auth0, key: client-secret}
        maxAuthAge: 15m
    roleBindings:
      - name: platform-admins
        role: user-admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: auth0, name: meshi-admins}
      - name: platform
        role: admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: auth0, name: meshi-admins}
```

- `issuer` is `https://<Domain>/`, with the slash, compared exactly.
- `allowedGroups: [meshi]` lets in only people with the role `meshi`;
  the admins in the example hold both roles.
- `emailVerified: required` allows `Email` bindings and
  `allowedEmailDomains`; leave it out when your connections do not
  verify emails.

### Generic OIDC

Any other OpenID Connect provider: Dex, Authentik, Zitadel, AD FS and
others. The provider must offer discovery at
`<issuer>/.well-known/openid-configuration`. meshi always sends a PKCE
challenge (S256), and refuses a provider whose discovery document lists
challenge methods without S256.

1. Register a confidential web client with the redirect URI
   `https://meshi.example.com/auth/callback/<id>`, the authorization
   code grant and the scopes `openid`, `profile` and `email`.
2. Put the groups into a claim of the ID token, or of userinfo. A
   provider that sends them only for an extra scope, as Dex does for
   `groups`, needs that scope in `extraScopes`.
3. Create the Secret with the client secret.

```yaml
api:
  auth:
    publicURL: https://meshi.example.com
    identityProviders:
      - id: ldap
        displayName: Company directory
        oidc:
          issuer: https://dex.example.com
          usernameClaim: preferred_username
          groupsClaim: groups
          restrictedByProvider: true
        clientID: meshi
        clientSecretRef: {name: meshi-idp-dex, key: client-secret}
        # Dex sends the groups only for this scope.
        extraScopes: [groups]
    roleBindings:
      - name: platform-admins
        role: user-admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: ldap, name: meshi-admins}
      - name: platform
        role: admin
        namespaces: ["*"]
        subjects:
          - {kind: Group, provider: ldap, name: meshi-admins}
```

| Field of `oidc` | Default | What it does |
|---|---|---|
| `issuer` | | the issuer, https, compared exactly (a trailing slash counts) |
| `usernameClaim` | `preferred_username`, then `email`, then `sub` | the claim that names the person |
| `emailClaim` | `email` | the claim with the email |
| `emailVerified` | `ignore` | `required`: an email counts only with `email_verified` true, and `Email` bindings and `allowedEmailDomains` are allowed |
| `groupsClaim` | `groups` | the claim with the groups |
| `groupsFromUserinfo` | `false` | read the groups from userinfo instead of the ID token |
| `allowedGroups` | | only members of these groups sign in |
| `allowedEmailDomains` | | only verified emails of these domains sign in |
| `restrictedByProvider` | `false` | the provider lets only people meant for meshi sign in |

One of `allowedGroups`, `allowedEmailDomains` or `restrictedByProvider`
is required. For LDAP and Active Directory, run an OpenID Connect
provider in front of them, such as Dex with its LDAP connector, and
sign in through it as in the example above.

## Auth mode none behind oauth2-proxy

`api.auth.mode: none` (`--auth-mode none`) turns authentication off:
every request is `admin`'s, there are no roles and no viewer, and the
UI shows no sign-in page. Use it only behind a proxy that authenticates
people, such as [oauth2-proxy](https://oauth2-proxy.github.io/oauth2-proxy/),
and only with a NetworkPolicy that lets nothing but the proxy reach
meshi. The chart refuses the mode without `networkPolicy.enabled` and
`networkPolicy.apiFrom`, unless `api.auth.allowUnrestrictedNone: true`
says that something else limits who reaches meshi.

`api.auth.proxyUserHeader` (`--proxy-user-header`) names the request
header in which the proxy names the person. meshi reads it only on
requests whose connection comes from an address in `api.trustedProxies`,
and records the person as `proxy:<name>` in the audit log and in
`requestedBy`. Requests from elsewhere, or without the header, are
`anonymous`. The header gives no role. The chart refuses it with
`allowUnrestrictedNone` or with empty `trustedProxies`: anyone could
name themselves otherwise.

oauth2-proxy as the reverse proxy in front of meshi sends the person's
email upstream as `X-Forwarded-Email`. Here oauth2-proxy runs in
`meshi-system`; for another namespace, add a `namespaceSelector` to the
peer:

```yaml
api:
  # oauth2-proxy passes the Host of the request on: the Ingress's name.
  allowedHosts: [meshi.example.com]
  # oauth2-proxy's pods
  trustedProxies: [10.244.0.0/16]
  auth:
    mode: none
    proxyUserHeader: X-Forwarded-Email
networkPolicy:
  enabled: true
  apiFrom:
    - podSelector:
        matchLabels:
          app.kubernetes.io/name: oauth2-proxy
```

oauth2-proxy's arguments for this:

```text
--upstream=http://meshi.meshi-system.svc.cluster.local:80/
--pass-user-headers=true
--pass-authorization-header=false
```

With ingress-nginx's external authentication (`auth-url` pointing at
oauth2-proxy, which then runs with `--set-xauthrequest`) the header is
`X-Auth-Request-Email`, passed on with the annotation
`nginx.ingress.kubernetes.io/auth-response-headers`; `trustedProxies`
and `apiFrom` then name the Ingress controller.

- Every change must carry `X-Meshi-CSRF: 1` in this mode, also with an
  `Authorization` header: the proxy may add one to every request, a
  browser's too. The UI sends it; scripts add
  `-H 'X-Meshi-CSRF: 1'`.
- meshi ignores `Authorization` in this mode; the proxy need not pass
  the person's provider token on (`--pass-authorization-header=false`).
- Do not port-forward to meshi in this mode: a port-forward skips the
  proxy, and while it runs every program on your machine can act as
  admin.

With clusterctl, auth mode `none` and `--proxy-user-header` need a
patched Deployment; the chart sets both from the values.

## Runbooks

### Nobody can manage access

The last user-admin left, or their group was renamed. The shared
tokens cannot help: they never manage access. Add a configuration
binding to your values file and upgrade with it:

```yaml
api:
  auth:
    publicURL: https://meshi.example.com
    identityProviders:
      - id: google
        displayName: Google
        google:
          domains: [example.com]
        clientID: 1234567890-abc.apps.googleusercontent.com
        clientSecretRef: {name: meshi-idp-google, key: client-secret}
    roleBindings:
      # ... the bindings you have, then:
      - name: recovery
        role: user-admin
        namespaces: ["*"]
        subjects:
          - {kind: Email, provider: google, name: alice@example.com}
```

```console
$ helm upgrade meshi oci://ghcr.io/ofzhur/charts/meshi -n meshi-system -f meshi-values.yaml
```

Keep the whole list in the file: `--set-json` on `roleBindings` would
replace it. With `existingConfigMap`, add the binding to its
`auth.yaml`. Without Kubernetes, add it to the `auth.yaml` that
`--auth-config` names; meshi reads it again within 10 seconds. Where there is
none, [write one](install.md#an-authyaml-of-your-own) with the binding in it. A
user-admin who is only disabled, inactive or locked out needs no binding:
[A locked-out administrator](#a-locked-out-administrator). Or, on
Kubernetes, with rights to write `MeshiRoleBinding` objects in
`meshi-system`:

```yaml
apiVersion: auth.meshi.zhurko.de/v1alpha1
kind: MeshiRoleBinding
metadata:
  name: recovery
  namespace: meshi-system
spec:
  role: user-admin
  namespaces: ["*"]
  subjects:
    - {kind: User, name: admin}
  description: Recovery after the last user-admin left. Remove after use.
```

Sign in as that person, give the real user-admins their bindings, then
remove the recovery binding.

### Lost bootstrap password

- The Secret `meshi-auth-bootstrap` still exists: read it again with
  the command in [The first administrator](#the-first-administrator).
  Without Kubernetes, `meshi user initial-password` prints the password,
  or says why there is none any more, with the command that makes a new
  one.
- It is gone: the password was used, or it expired unused after 24
  hours (meshi logs "the bootstrap password expired unused"). Reset the
  user through Kubernetes, as in [Resets](#resets), and read the new
  temporary password from `meshi-auth-resets-<uid>`; without Kubernetes,
  `meshi user reset-password admin --reason "…"` prints it, also when
  nobody has signed in yet. The user keeps their role bindings.
- The user chose a password and lost it: the same reset, or a
  user-admin's **Reset password…**.

### A locked-out administrator

In the commands `admin` stands for the user's name.

- **Locked after failed sign-ins**: sessions that were open keep
  working. Wait `lockout.duration` (30 minutes), or let another
  user-admin **Unlock…** the user. Without one, a reset through
  Kubernetes, or with `meshi user reset-password`, clears the lockout and
  gives a temporary password.
- **Lost the phone**: sign in with a recovery code, and set up a new app
  in the dialog that follows
  ([Two-factor authentication](#two-factor-authentication)).
- **Lost the phone and the recovery codes**: another user-admin's
  **Reset two-factor…**, or a reset through Kubernetes with
  `"mfa":true`, or `meshi user reset-password admin --reset-mfa --reason
  "lost phone, ticket 123"`. Each gives a temporary password.
- **Disabled**: another user-admin enables the user, or with kubectl:

  ```console
  $ kubectl -n meshi-system patch muser admin --type merge -p '{"spec":{"disabled":false}}'
  ```

  Without Kubernetes:

  ```console
  $ meshi user enable admin
  ```

- **Inactive** after `users.inactiveAfter` without sign-in: another
  user-admin's **Reactivate…**. A local user can sign in again after a
  reset through Kubernetes or with `meshi user reset-password` too, and
  where meshi has a database of its own `meshi user enable` does it
  without a new password. The last person who can manage access does not
  become inactive.

A provider user's lockout and MFA are the provider's.

### The identity provider is down

Use the shared admin token. If tokens are off, turn them on: the chart
makes them, or, where it kept their Secret, the same tokens come back, and
the pods roll:

```console
$ helm upgrade meshi oci://ghcr.io/ofzhur/charts/meshi -n meshi-system --reuse-values \
    --set api.auth.tokens.enabled=true --set api.auth.tokens.uiSignIn=true
$ kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d; echo
```

Without Kubernetes, set `tokens.uiSignIn: true` in `auth.yaml`, which
meshi reads again within 10 seconds, and print the token. Where there is
none, `meshi token rotate admin` makes one first:

```console
$ meshi token show admin
```

Sessions of provider users that are open keep working until they end.
Turn the tokens off again when the provider is back. Every use is in
the audit log (`auth.token.session`, and `requestedBy: token:admin`).
A local break-glass user with `admin` serves the same purpose without
a shared token.

### Rotating a client secret

1. Create a second secret at the provider (GitHub, Entra ID and Okta
   allow two at once).
2. Put it into the Secret:

   ```console
   $ kubectl -n meshi-system create secret generic meshi-idp-corp --from-literal=client-secret='<new client secret>' \
       --dry-run=client -o yaml | kubectl apply -f -
   ```

   Without Kubernetes, with `--yes`, as it replaces a value that meshi
   cannot give back:

   ```console
   $ meshi secret set meshi-idp-corp client-secret --yes < new-client-secret.txt
   ```

3. meshi reads it within 5 minutes. Run a test sign-in.
4. Update `clientSecretExpires` in the values, or in `auth.yaml`.
5. Delete the old secret at the provider.

### Rotating the keyring

On a schedule there is nothing to do: the leader adds a key every
`sessions.keyRotationInterval` (30 days), the oldest of three leaves,
and sessions go on. To rotate sooner without signing people out, set
`keyRotationInterval: 24h` for a day, then set it back.

At once, after a leak, which signs everyone out:

```console
$ kubectl -n meshi-system delete secret meshi-auth-keyring
$ kubectl -n meshi-system delete meshisessions --all
```

Each replica makes or reads a new keyring within 30 seconds (it is
recorded as `keyring.created`). Sign-ins that were under way fail and
are started again.

Without Kubernetes one command does both, and is recorded as
`keyring.replaced`:

```console
$ meshi keyring rotate
```

With a database on a PostgreSQL server each meshi takes the new keyring within 30
seconds. Until then a sign-in can fail, or its session can end again: sign in after
that.

### Revoking a user everywhere

- **Disable the user**: **Administration → Users → Disable…** with a
  reason. Every session of the user ends at once, and sign-in is
  refused. `kubectl -n meshi-system patch muser bob --type merge -p
  '{"spec":{"disabled":true}}'` does the same.
- **Sign out everywhere…** ends the sessions but lets the person sign in
  again.
- Disable rather than delete a provider user: a deleted provider user
  who still matches a `Group` or `Email` binding is created again at
  their next sign-in, if the provider still lets them in. A disabled
  user stays disabled.
- Disable the person at the provider too, and remove them from bindings
  that name them.
- Rotate the shared tokens the person knew ([Security](security.md)).

### A user that cannot be deleted

A local user deleted while meshi does not run keeps the finalizer
`auth.meshi.zhurko.de/credentials` until meshi runs again and deletes
the user's Secret. If meshi will not run again there, remove the
finalizer and the Secret yourself:

```console
$ uid=$(kubectl -n meshi-system get muser alice -o jsonpath='{.metadata.uid}')
$ kubectl -n meshi-system patch muser alice --type merge -p '{"metadata":{"finalizers":null}}'
$ kubectl -n meshi-system delete secret meshi-auth-users-$uid meshi-auth-resets-$uid --ignore-not-found
```

## Troubleshooting

### On the sign-in page

A failed provider sign-in returns to `/?signin_error=<code>&ref=<request ID>`.
The page shows a sentence per code and the reference; the code itself
is not shown. A user-admin finds the details by the reference: the
`requestID` of `auth.login.failure` in the audit log, and meshi's log
line "provider sign-in refused" with the failed check and its message.

| Code | Means | What to check |
|---|---|---|
| `no_access` | the person signed in at the provider, but no binding names them | run a test sign-in as the person and grant a role to their subject or a group |
| `restricted` | not in an allowed domain, organization, team or group | the restriction of the provider; with GitHub, whether the organization approved the app and the person authorized it for SAML single sign-on |
| `mfa_required` | `requireMFA` or `requireACR` did not pass | the `amr` and `acr` the provider sends (test sign-in), and its MFA policy |
| `auth_too_old` | the provider's `auth_time` is older than `maxAuthAge` | the person signs out at the provider and in again; or the provider does not send `auth_time` |
| `email_unverified` | an email-based check met an unverified email | the provider's email verification; `emailVerified` |
| `identity_conflict` | another subject of the provider holds the pinned email | delete the old user, or bind by `Subject` |
| `too_many_groups` | Entra's group overage, or more than 1,000 groups | send only the groups assigned to the application, or app roles |
| `user_disabled`, `user_inactive` | the `MeshiUser` is disabled, or inactive | enable or **Reactivate…** the user |
| `provider_unavailable` | the provider is not ready, or did not answer | **Administration → Identity providers** says why: discovery, the client secret, the network |
| `provider_error` | the provider answered with an error, or something meshi could not use | meshi's log line names the provider's error code; often a wrong redirect URI or client secret |
| `login_expired`, `state_mismatch` | the sign-in took more than 10 minutes, was started in another tab, or its answer did not belong to this browser | try again in one tab; a provider answer with a foreign `iss` also ends here |
| `invalid_token` | the provider's ID token or userinfo answer failed a check | issuer, client ID, the clocks; a userinfo JWT of another issuer or client |
| `auth_unavailable` | meshi cannot read its keyring | the keyring Secret and the secret store |
| `too_many_failures` | more than 30 provider sign-ins started from one address in a minute | wait a minute; behind an Ingress, `trustedProxies` |

### From the API

| Status and code | Means | What to do |
|---|---|---|
| `401 unauthorized` | no credentials | sign in, or send a token |
| `401 invalid_token` | a bearer token that is no shared token | the token; one shorter than 32 characters turns its role off |
| `401 invalid_session` | a session cookie that is malformed or fails its check, or a sign-in step that is expired, or whose person got another password or app meanwhile | sign in again; a session record changed outside meshi is recorded as `session.mac_invalid` |
| `401 session_ended` | the session ended, with a reason ([Sessions](#sessions)) | sign in again |
| `401 page_value_required` | over `http`, the cookie of a local user came without the value of its page ([Sign-in over http](#sign-in-over-http)) | reload the page and sign in again; a script sends `X-Meshi-Page` |
| `401 invalid_credentials` | a local sign-in failed | the sentence says what to check; the lockout counts it |
| `401 user_disabled`, `401 user_inactive` | a local user who may not sign in | enable or reactivate the user |
| `403 forbidden` | a permission the caller lacks, with the permission and namespace | a binding that gives it |
| `403 escalation` | a change that would give someone a permission the caller lacks | someone who holds it makes the change |
| `403 self_grant` | a change of a binding that names the caller | another user-admin makes it |
| `403 csrf_header_missing` | a change without `X-Meshi-CSRF: 1` and without a bearer token | add the header |
| `403 second_factor_required` | the change lets somebody in or gives a right, and the last [second factor](#asking-again-for-the-second-factor) is too old, or this page has none | answer the page's question; when it asks nothing, reload it. A script sends `X-Meshi-Factor` |
| `403 second_factor_unavailable` | meshi cannot check a second factor of this person, or their sign-in is too long ago; `reason` says which | [who is asked for what](#asking-again-for-the-second-factor) |
| `409 last_user_admin` | the change would leave no user-admin | grant `user-admin` to someone else first |
| `409 conflict` | a configuration binding, a stale `resourceVersion`, a name taken | change configuration bindings in the values |
| `409 code_used` | the code of the app was used already, perhaps at the sign-in | wait for the next one |
| `421 misdirected_host` | a host name meshi does not answer | add it to `api.allowedHosts`, or use the Ingress host |
| `422 password_policy` | a new password breaks a rule; the rules are listed | choose another |
| `422 unknown_user` | a binding names a `User` that does not exist | bind a provider user by `Subject` first |
| `429 too_many_failures` | the throttle of the client address or the user name | wait `Retry-After`; behind an Ingress, `trustedProxies` |
| `429 too_many_streams` | an event stream limit | close tabs |
| `503 auth_unavailable` | no keyring yet, or the secret store does not answer | the keyring Secret, `meshi_auth_keyring_stale_seconds`; the UI retries by itself |

More symptoms:

- **A provider stays "Unavailable".** **Administration → Identity
  providers** shows the reason. Check that the Secret of
  `clientSecretRef` exists with its key, that meshi reaches the issuer
  (NetworkPolicy egress, `HTTPS_PROXY`), and for a private CA,
  `caConfigMap`.
- **Every sign-in seems to come from one address**, and the throttle
  hits everyone: `api.trustedProxies` does not list the Ingress
  controller.
- **The sign-in page shows only the token field.** The browser is on
  another host than `publicURL`'s (a port-forward to an installation
  served on its Ingress), or `auth.yaml` was refused:
  `meshi_auth_config_valid` is 0 and meshi's log says why.
- **It only names another address, `http://127.0.0.1:8080`.** This is a
  meshi without Kubernetes and without an `auth.yaml`, and you have opened it
  under another name or address: over `http` people sign in on the machine
  itself only. Open a tunnel, `ssh -L 8080:127.0.0.1:8080 <machine>`, and the
  same address on your own machine, or put [HTTPS](install.md#sign-in-for-people)
  in front.
- **"Nobody can sign in here yet: neither users nor a shared token is set
  up for this page."** The same without a shared token, so that there is no
  field for one either. Set `api.auth.publicURL` and local users or a
  provider (without Kubernetes with `--sign-in=two-factor` or in
  `auth.yaml`), or a shared token (`api.auth.tokens.enabled`, or `meshi token rotate admin`). When they are
  set already, `auth.yaml` was refused: look at `meshi_auth_config_valid`
  and at meshi's log.
- **The redirect fails at the provider** (`redirect_uri_mismatch` or
  similar): the registered URI must be exactly
  `<publicURL>/auth/callback/<id>`, with the port of `publicURL` if it
  has one.

[Troubleshooting](troubleshooting.md) covers the rest of meshi.

## Known limits

- A provider session keeps the groups of its sign-in until it ends, or
  until the user is signed out or disabled. A change at the provider
  applies at the next sign-in: within `sessions.absoluteTimeout` at
  most.
- Sign-ins at the same time on several replicas can leave more than
  `maxPerUser` sessions for a short time; the user's next sign-in trims
  them, and the clean-up does not.
- After `publicURL` is removed, the administration routes stay until
  meshi restarts; they then ignore cookies and refuse shared tokens.
- Lowering `local.password.maxLength` refuses longer existing passwords
  at sign-in until a reset.
- Deleting a binding is not checked for escalation, as in Kubernetes.
  A user-admin may disable, delete or unbind users whose grants they do
  not hold. That can lock someone out, but gives nobody more; the last
  user-admin stays.
- Changes made with kubectl skip the rules of the API; they are
  recorded as `auth.external-change`.
- Who has no second factor that meshi can check is not [asked
  again](#asking-again-for-the-second-factor): a local user without an app,
  people of GitHub and Google, and of a provider without `maxAuthAge`. An
  open session of such a user-admin is still enough to let somebody in, unless
  [terminals](#terminals-on-hosts) are on.
- The throttles live in each replica's memory: several replicas
  multiply them. The lockout counter is in the user's status and
  shared.
- There are no personal API tokens for automation yet: scripts use the
  shared tokens, or go through a proxy ([roadmap](roadmap.md)).

## See also

- [Security](security.md): the threat model, cookies and CSRF, the
  keyring, the audit log and its events, what meshi provides and what
  stays with you.
- [The chart](helm.md) and [its values](../charts/meshi/README.md).
- [The REST API](api.md); `GET /api/v1/openapi.yaml` describes every
  sign-in and administration endpoint.
- [The UI](ui.md).
