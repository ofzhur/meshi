<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Security

meshi holds the keys to your servers: ISP credentials that can reset
them, and optionally an SSH key or password that logs in to them. This
page says where those secrets are, who can read them, who can make
meshi act, how people sign in, what meshi records about it, and how to
narrow each of these down. [Authentication](authentication.md) has the set-up of
sign-in; this page has what protects it. To report a vulnerability, see
[the end of this page](#reporting-a-vulnerability).

## What is at stake

| meshi holds or can do | Who gets it |
|---|---|
| ISP credentials (Robot web service users, Cloud API tokens) in Secrets | meshi's ServiceAccount reads them; anyone who can read Secrets in the account's namespace; anyone who may create or update `meshiaccounts` there could name a Secret with a `password` key as an account's SSH password, which meshi sends in clear to the servers it inspects: meshi refuses a Secret that an account of the namespace names as its credentials ([rights on meshi's objects](#what-rights-on-meshis-objects-mean)) |
| Power operations on every server of every account | whoever holds `hosts.operate` in the host's namespace (`hosts.force` for claimed hosts); the shared `admin` token; anyone who may patch `MeshiHost` objects |
| A server's boot into the ISP's rescue system and back (`acquire-rescue`), which stops what runs on it | whoever holds `hosts.operate` and `hosts.update` in the host's namespace; the shared `admin` token; anyone who may patch `MeshiHost` objects; meshi itself, for a server that waited there and restarted, where [the account wants its servers there](#a-server-that-meshi-moves-back), and for a [new server](#new-servers-that-meshi-restarts), where the account says so |
| Installing an operating system on a server (`install`): it restarts the server twice, or once where it waits in the rescue system, and writes over what the decision about its disks lets go | whoever holds `hosts.operate` and `hosts.install` in the host's namespace; the shared `admin` token; every request in auth mode `none`; anyone who may patch `MeshiHost` objects, without the typed name. What may be lost is what a decision allows: whoever holds `hosts.install`, or may write `MeshiHostDisks` objects, decides that |
| A shell on a server, as the user that meshi logs in as, root by default. Only while `terminal.enabled` is on, which it is not unless somebody turns it on | a signed-in person who holds `hosts.shell` in the host's namespace and proves a second factor ([the terminal](#the-terminal)); no shared token, and nobody in auth mode `none` |
| The reverse DNS entries of every server's addresses at the ISP | whoever holds `hosts.operate` and `hosts.update` in the host's namespace; the shared `admin` token; anyone who may patch `MeshiHost` objects |
| SSH keys and passwords for inspection, which log in to the servers | meshi's ServiceAccount; anyone who can read Secrets in the account's namespace; for a password, also whoever runs the server an inspection reaches: anyone who may patch `meshihosts/status` and request an inspection can set a host's IPv4 address and recorded host key to a server of their own and receive the password ([SSH inspection](#ssh-inspection)) |
| A password or key that somebody gave meshi for one server | meshi's ServiceAccount; anyone who can read Secrets in the host's namespace; for a password, the server whose host key somebody confirmed for it ([a login of the server's own](#a-login-of-the-servers-own)) |
| The machine configuration of an install of Talos, which holds the secrets of a cluster, while the install waits and runs | meshi's ServiceAccount; anyone who can read Secrets in the host's namespace; the server that the install goes to: anyone who may patch `meshihosts/status` can have it be one of their own ([the machine configuration of Talos](#the-machine-configuration-of-talos)) |
| The inventory: addresses, prices, hardware with serial numbers, contract details | whoever holds `inventory.read` in the namespace; both shared tokens; anyone who may read `MeshiHost` objects |
| What is on the servers' disks: names of volumes, labels, mount points, systems and their host names, and how much is used; after an `inspect` with `folders`, the names of the largest folders on each system's root; no names or contents of files | whoever holds `inventory.read` in the namespace, the names of those folders only with `hosts.install`; both shared tokens, those names only the `admin` token; anyone who may read `MeshiHostDisks` objects, those names included, and in short whoever may read `MeshiHost` objects |
| OS profiles of your own: the users, the keys and the scripts run as root before the first boot that servers get when one is installed | read whole by whoever holds `inventory.read` in the namespace, or may read `MeshiOSProfile` objects; written by whoever holds `accounts.write` there, the shared `admin` token, and anyone who may write `MeshiOSProfile` objects |
| Outbound HTTPS to each account's API URL, outbound SSH to the hosts | whoever can create accounts or write their Secrets decides where to; whoever holds `hosts.update` in a host's namespace chooses the SSH port of that one server |
| Outbound HTTPS to ump's storage | whoever sets meshi's flag `--ump-storage` decides where to; whoever can change that storage decides what the published OS profiles say |
| Who may do what in meshi: users, role bindings, `auth.yaml` | user-admins (`access.manage`) through the API; anyone who may write `MeshiRoleBinding` or `MeshiUser` objects, or the ConfigMap `meshi-auth`, in `meshi-system` |
| The session keyring, local users' password hashes, TOTP seeds and recovery code hashes | meshi's ServiceAccount; anyone who can read Secrets in `meshi-system` |
| The audit log | your log pipeline, which collects meshi's stderr |

The rest of this page goes through these one by one. It speaks of meshi
on Kubernetes. [Without Kubernetes](install.md#without-kubernetes) the
same things are in files on one machine, and [meshi's
database](#meshis-database) says who can do what with them; sign-in,
roles, sessions, the audit log and the SSH rules are the same.

## Sign-in and its threats

People sign in as themselves: as local users with a password and a TOTP
code, which a new release of the chart starts with, or through an identity
provider (OpenID Connect, or GitHub over OAuth). Role bindings give them
roles per namespace. Shared tokens, `admin` and `viewer`, are for scripts;
an installation from before may have them alone. In auth mode `none` a proxy
in front of meshi does the sign-in.
[Sign-in methods](authentication.md#sign-in-methods) has the details;
without `publicURL` nothing of the session machinery runs: meshi sets and
reads no cookie and makes no objects.

Without Kubernetes a new meshi begins with a person, a password and a TOTP
code, and has no shared token ([the first start](#the-first-start-without-kubernetes)).

Whoever reaches meshi's address, people with an account at the
identity provider but no role in meshi, a page on another site in the
browser of a signed-in person, and people with a role in meshi are the
ones these defences are for. People with Kubernetes rights in
`meshi-system` are trusted as much as meshi itself
([Rights in meshi's namespace](#rights-in-meshis-namespace)).

| Threat | Defence | What remains |
|---|---|---|
| Guessing local passwords | Argon2id; a lockout after 10 failures for 30 minutes; a throttle per client address; a list of 100,000 common passwords refused; TOTP required by default | Password spraying below the throttle, slowed by the hash and stopped by the second factor |
| Locking out a known local user on purpose | Local user names are shown only to holders of `access.read`; a lockout does not end running sessions; provider sign-in is not affected; a user-admin or a Kubernetes reset unlocks; `auth.lockout` names the addresses | Anyone who knows a local user's name can keep it locked, 10 attempts every 30 minutes ([Known limits](#known-limits)) |
| Learning which user names exist, or which factor was right | One answer for unknown names, wrong passwords, provider users and locked users; a dummy hash for those without a password; the password step answers no sooner than 300 ms; with TOTP required, a wrong password still leads to the code step, which then fails | Timing under heavy load |
| A lost or stolen phone, a stolen password | A new app needs the password and a code of the app or a recovery code; a reset by somebody else gives a new password with it, so that the old one alone sets up no app | Whoever has the password **and one** recovery code can sign in and set up an app of their own: keep the codes apart from the password. A reset of the user ends it |
| Guessing shared tokens | At least 32 characters; failures counted per client address, throttled and recorded | None in practice: the length makes guessing impractical |
| A stolen session (cross-site scripting, a copied cookie, a shared machine) | An `HttpOnly`, `SameSite=Strict` cookie, `Secure` with the `__Host-` prefix on https; a strict CSP without inline scripts; 15 minutes idle, 8 hours absolute; sessions listed with address and times; revocation at once; [a second factor again](#a-second-factor-again) before anything that lets somebody in or gives a right, and before [a terminal](#the-terminal) | A copied cookie works from anywhere until one of these ends it, for everything else the person may do. A user-admin whom meshi cannot ask (without an app, from GitHub or Google) is not asked, unless terminals are on: then they are refused. meshi does not bind sessions to addresses, which change on mobile networks and behind proxies |
| Cross-site request forgery | `http.CrossOriginProtection`; `X-Meshi-CSRF: 1` on every change without a bearer token, sign-in and sign-out included; JSON bodies only; no CORS; a [terminal's](#the-terminal) WebSocket only from meshi's own origin, to the letter, and with a ticket that no other site has | None known |
| Forced sign-in, login CSRF, session fixation | The sign-in routes need the CSRF header; a provider sign-in started from another site is sent to the sign-in page instead; a new session name and secret at every sign-in; the session the browser had is ended; the login state is sealed and bound to `state` | On an `http` loopback `publicURL` (no `__Host-` prefix) any web server on the same machine can read and set meshi's cookies: browsers do not keep cookies apart by port. The cookie of a local user then opens nothing [without its page's value](#over-http-the-value-of-the-page) |
| A `Host` header for another name (DNS rebinding, cache poisoning) | `421 misdirected_host` for names not allowed; redirect URIs come from `publicURL`, never from `Host` | |
| Open redirects after sign-in or sign-out | The return path must be a path on meshi; the logout target is the provider's `end_session_endpoint` with a fixed `post_logout_redirect_uri`; the sign-in page shows a fixed sentence per error code, never text from the query | |
| Mix-up of identity providers, code injection | A redirect URI per provider; the provider in the sealed login state must be the callback's; the `iss` response parameter (RFC 9207) checked when the provider sends or announces it; PKCE with S256 and a `nonce` | |
| Anyone at a big provider signs in | Required restrictions per preset (Google domains, GitHub organizations, the Entra tenant, groups or `restrictedByProvider` for the others); no user and no session without a binding | |
| A changed email or user name takes over an account | Users are keyed by the provider's subject, compared exactly (Entra's `tid` and `oid`, GitHub's numeric ID); email bindings only where the provider verifies email | |
| Stale group membership | Groups are read at sign-in and kept in the session; sessions end after 8 hours at most; disabling the user in meshi ends their sessions at once | Up to `sessions.absoluteTimeout` after removal at the provider |
| Escalation through access management | [The binding rules](#role-bindings-and-escalation); shared tokens never manage access; providers only in the values or `auth.yaml` | Bindings written with kubectl, and group membership at the provider, are outside these rules |
| Changes behind meshi's back | `auth.external-change` for users and bindings changed outside meshi's API; a MAC on every session record | People with Kubernetes rights in `meshi-system` are trusted |
| Overwriting meshi's own Secrets through an account | [The Secret guards](#guards-on-meshis-own-secrets) | |
| Memory and CPU exhaustion | 4 hashes at a time per replica; the throttles; caps on sessions and event streams; server timeouts | |
| Codes, tokens and secrets in logs | Request logs carry the path, never the query; provider errors are logged by code and status, never by body; [the audit log](#the-audit-log) holds no secret | The Ingress controller's access log holds the callback's query ([Known limits](#known-limits)) |
| Everyone signed out while the secret store does not answer | The keyring stays in memory; a replica without it answers `503 auth_unavailable`, never `401`, and the UI keeps the session | A replica that starts during the outage serves no sessions until the store answers; bearer tokens work throughout |

## API tokens

Every request under `/api/v1` authenticates, except the sign-in routes,
`GET /api/v1/auth/methods` and `/api/v1/openapi.yaml`. Scripts send a
bearer token (`Authorization: Bearer <token>`). There are two shared
tokens, one per role, in files under `--tokens-dir` (`/etc/meshi/tokens`):
`admin` and `viewer`. They are for scripts and break-glass: a token has no
name and no second factor, so whoever has the admin token can do what
`admin` may, wherever they got it. Turn on none that nobody needs.

### Where they come from

A new release of the chart has none, and accepts none, when the values say
nothing of sign-in. With `api.auth.tokens.enabled: true`, in a release with
the tokens alone ([which](helm.md#how-people-sign-in)), and in one whose
values say themselves how people sign in (`api.auth.identityProviders`,
`api.auth.local.enabled` or `api.auth.roleBindings`), the chart creates the
Secret `meshi-api-tokens` in `meshi-system`, with
a random token of 48 characters under `admin` and one under `viewer`,
and mounts it at `/etc/meshi/tokens`. `api.auth.tokens.enabled: false` ends
that: no token is accepted. Read a token with:

```console
$ kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d; echo
```

Anyone who can read Secrets in `meshi-system` can read the tokens.
Keep that right to the people who administer meshi.

Without Kubernetes they are the files `admin` and `viewer` of the
directory `tokens` beside the database, which only the user who runs
meshi can read ([the files](install.md#the-files)). meshi makes them at
its start only where they are the way to sign in: with `--sign-in=token`,
with a database from before that flag, and on an address in the network
without HTTPS ([sign-in for people](install.md#sign-in-for-people)). They
have 64 random hexadecimal digits each, and the log says where they are,
never what is in them. Where people have accounts of their own there is no
token until somebody makes one, with the second of these commands. The
first one reads it:

```console
$ meshi token show admin
$ meshi token rotate admin
```

A token of your own must have at least 32 characters (`openssl rand
-hex 32` makes one of 64). A shorter one turns its role off, and meshi
logs the ERROR `token file admin has 20 characters; at least 32 are
required; the role is off` (with its numbers). A file may also hold
a verifier instead of the token, `sha256:` and the 64 hex digits of the
token's SHA-256, for a token that is kept elsewhere: then nobody who
reads the Secret learns the token.

```console
$ printf '%s' "$TOKEN" | sha256sum | awk '{print "sha256:" $1}'
```

### Rotating a token

Replace the token in the Secret:

```console
$ kubectl -n meshi-system patch secret meshi-api-tokens --type merge \
    -p "{\"stringData\": {\"admin\": \"$(openssl rand -hex 32)\"}}"
```

Kubernetes updates the mounted file within a minute or two, and meshi
re-reads token files when they change (it looks at most every 5
seconds): no restart is needed. From then on the old token is refused
with `401`, and open event streams (`GET /api/v1/events`) of the old
token end too, at the stream's next write or keepalive (25 seconds at
most); their reconnect gets the `401`. UI sessions made with the old
token end (`token_rotated`). The UI then says `The API did not accept
the token any more. Sign in again.` and asks for the new one. Every
change of a token file is recorded as `auth.tokens.changed`, with the
first 8 hex digits of the token's SHA-256 (none for a token that is
refused).

Without Kubernetes a command makes a new random token and puts it into
the file of the role, and records that as `auth.token.rotated` with who
ran it; the rest is the same, without the wait for a mounted file:

```console
$ meshi token rotate admin
$ meshi token show admin
```

A token of your own you write into the file yourself.

Rotate when someone who knew the token leaves, and when a token may
have been exposed (pasted into a ticket, a terminal recording, a log).

**`helm rollback` undoes a rotation.** A release's revisions hold the tokens
of their time, so with Helm 3 the old token works again after a rollback to
a revision from before the rotation, and a role that you turned off is on
again. Helm 4 may end the rollback with a conflict on `meshi-api-tokens`
instead. Look at the Secret after a rollback, and rotate again. `helm
upgrade` always keeps what the Secret holds.

### Turning a role off

An empty or missing file turns that role off: every token is refused
for it, and its open event streams end as after a rotation. To turn
off the viewer role, empty its key or remove it:

```console
$ kubectl -n meshi-system patch secret meshi-api-tokens --type merge -p '{"stringData": {"viewer": ""}}'
$ kubectl -n meshi-system patch secret meshi-api-tokens --type json -p '[{"op": "remove", "path": "/data/viewer"}]'
```

Without Kubernetes, empty the file `tokens/viewer` or remove it. `meshi
token rotate viewer` turns the role on again.

A chart upgrade keeps the Secret exactly as it is, so a role turned off
either way stays off ([the chart](helm.md#the-api-tokens)).
`api.auth.tokens.enabled: false` turns both off (`--tokens-dir=`), when
people sign in through a provider or as local users.

With both roles off and no sign-in, the API refuses every request; meshi
says so in its log at startup.

### What a token is and is not

- A token is shared: everyone with the admin token is `admin`. What
  they do is recorded as `token:admin`, not with a person's name. For
  accountability per person, let people [sign in](authentication.md)
  and keep the tokens for scripts and break-glass. The UI says so to whoever
  is there with the admin token, and names the one line that brings people
  on this meshi ([in the UI](ui.md#with-an-api-token)). Turn the viewer
  token off when nobody needs it.
- A token never manages access: users, role bindings and sessions need
  `access.read` or `access.manage`, which no shared token holds. A
  token is `admin` or `viewer` in every watched namespace.
- Without `publicURL`, the UI keeps the token in the browser tab's
  `sessionStorage`: it survives a reload and is gone when the tab
  closes. At `publicURL`, a token typed into the UI is exchanged for
  a session, and the UI forgets it; `api.auth.tokens.uiSignIn: false`
  hides the token field there. At any other address, `localhost` beside a
  `publicURL` of `http://127.0.0.1:8080` included, the token stays in the
  tab as without `publicURL`. A bearer token never makes a cookie.
- Tokens are compared in constant time; meshi keeps only their SHA-256.
- `meshi_api_token_uses_total` counts each role's requests. Alert on
  uses of the admin token where it is break-glass only.

## Roles

A role is a set of permissions. Bindings give roles to people per
namespace ([Role bindings](authentication.md#role-bindings)).

| Permission | Allows |
|---|---|
| `inventory.read` | read hosts, accounts (without credentials), OS profiles (whole, their userdata included), the summary and the event stream; ask what a decision about a server's disks would do (`POST .../disks/plan`) |
| `hosts.operate` | host actions without `force`: refresh, inspect, acquire, power operations; every action needs it |
| `hosts.update` | change a host: labels, settings, its price and date; archive and restore it; with `hosts.operate`, set the reverse DNS of its addresses (`set-rdns`), accept a host that is not acquired (`accept`), acquire it through the ISP's rescue system, which restarts the server (`acquire-rescue`), and leave a server alone (`hold`); take a decision about a server's disks back (`DELETE .../disks/decision`); set and remove a [login of the server's own](#a-login-of-the-servers-own) (`PUT` and `DELETE .../login`), which starts no login, and read the host key that the server shows (`POST .../login/host-key`) |
| `accounts.sync` | start an account's sync |
| `hosts.install` | save a decision about a server's disks (`PUT .../disks/decision`), one that lets others erase them too; with `hosts.operate`, install an operating system on a server (`install`), release a held host (`release`), and with `disks=free` free its disks for others, and ask for an `inspect` with `folders`, which measures the largest folders on its systems' roots. It is the permission for whoever installs systems and decides about disks |
| `hosts.force` | power operations on hosts a cluster machine has claimed, and cancelling any operation on those (with `hosts.operate`) |
| `hosts.shell` | open [a terminal](#the-terminal) on a server, while `terminal.enabled` is on; for signed-in people alone, though the shared `admin` token has the role too |
| `hosts.delete` | delete hosts, archived ones too |
| `accounts.write` | create, change and delete accounts, set and rotate their credentials, choose their SSH key and have it registered at the ISP; create, change and delete OS profiles |
| `access.read` | read users, bindings, sessions, identity providers and the settings |
| `access.manage` | create and change users and bindings, reset credentials, end other people's sessions, run test sign-ins |

| Role | Permissions |
|---|---|
| `viewer` | `inventory.read` |
| `operator` | `viewer`'s, `hosts.operate`, `hosts.update`, `accounts.sync`, `hosts.install` |
| `admin` | `operator`'s, `hosts.force`, `hosts.shell`, `hosts.delete`, `accounts.write` |
| `user-admin` | `access.read`, `access.manage`; in all namespaces only |

- Lists show only the namespaces where the person holds
  `inventory.read`. An object in a namespace they cannot read answers
  `404`, as if it did not exist, and is recorded as `access.denied`
  (`not_found`).
- A refusal is `403` with the permission and the namespace that were
  missing, recorded as `access.denied`.
- Grants are computed again for every request, and before every event
  of a stream: a changed binding applies at once.
- The shared tokens are `admin` or `viewer` in every namespace, never
  `user-admin`. A viewer still sees the whole inventory, addresses and
  serial numbers included; hand it out as you would read access to an
  asset list.
- In auth mode `none` every request is `admin`'s ([Behind an
  authenticating proxy](#behind-an-authenticating-proxy)).

## Role bindings and escalation

Bindings come from three places: the chart's `api.auth.roleBindings`
and `auth.yaml` (configuration bindings, read-only in the API),
`MeshiRoleBinding` objects made in the UI or the API, and
`MeshiRoleBinding` objects written with kubectl. A binding names a role,
namespaces (or `"*"`), subjects (a `User`, a provider's `Group`,
`Email` or `Subject`), and may expire.

The API holds every change to these rules
([Rules for changing access](authentication.md#rules-for-changing-access)):

1. **No grant beyond your own permissions** (`403 escalation`). A
   change is checked against the binding as it is and as it would be.
   A delete is not checked, as in Kubernetes.
2. **No change to a binding that names you** (`403 self_grant`).
3. **The last user-admin stays** (`409 last_user_admin`).
4. **`user-admin` only in all namespaces**, `["*"]`, in the API and in a
   validation rule of the CRD.
5. **No access through someone else's credentials.** A password or
   two-factor reset needs every permission the target holds, and nobody
   resets their own credentials this way (`403 forbidden`); a new local
   user needs every permission existing bindings already give that name
   (`403 escalation`).
6. **Names of configuration bindings are reserved** (`409`).

More guards:

- A `User` binding that names no existing user is refused (`422
  unknown_user`).
- A first sign-in through a provider never takes the name of a user
  that a `User` binding names: the new user is called
  `<provider>-<username>`, then with 4, then 8 hex digits of a hash of
  the provider and subject.
- Subjects and user names are compared exactly. Groups and emails are
  compared after Unicode normalization (NFKC); emails and GitHub's
  groups also without case, the groups of other providers with it.
- Resets, unlock, reactivation, **Sign out everywhere** for a user,
  deleting a user and disabling or enabling one need a reason of 3 to
  500 characters, which the audit log records. Ending one session of
  someone else (`DELETE /api/v1/sessions/{name}`) takes no reason.
- A user's `external` and `type` cannot change once set; a
  `MeshiSession` cannot change at all.

Bindings written with kubectl skip all of this. meshi records each
such change as `auth.external-change`, with the actor
`kubernetes:<field manager>`, and the UI shows the binding's source.

### The shared admin token's limits

The admin token is a break-glass for the inventory, not for access: it
cannot list, create or change users, bindings or sessions, and cannot
sign anyone out. When nobody can manage access any more, the way back is
a configuration binding, in the values or in `auth.yaml`, or a reset
through Kubernetes or with `meshi user reset-password`
([Nobody can manage access](authentication.md#nobody-can-manage-access)).

## Sessions

With `publicURL` set, a sign-in makes a session: a `MeshiSession` object
in `meshi-system`, and a cookie in the browser.

### Cookies

| Cookie | `SameSite` | Lifetime | Holds |
|---|---|---|---|
| `__Host-meshi-session` | `Strict` | until the browser closes; the server ends it at its limits | `v1.<session name>.<secret>`; the secret is 32 random bytes |
| `__Host-meshi-login` | `Lax` | 10 minutes | the sealed state of a provider sign-in: provider, `state`, `nonce`, PKCE verifier, return path, the session it replaces |
| `__Host-meshi-step` | `Strict` | 10 minutes | the sealed state of a local sign-in between its steps |

- Every cookie is `HttpOnly`, `Path=/`, without `Domain`, and `Secure`
  with the `__Host-` prefix when `publicURL` is `https`: no other host,
  sibling host names included, can set or read them. With an `http`
  `publicURL` on `localhost`, `127.0.0.1` or `[::1]` (for a
  port-forward) the names lose the prefix (`meshi-session`) and the
  cookies lose `Secure`.
- The login cookie is `Lax` because the provider sends the browser back
  with a top-level navigation from its own site.
- Sealed cookies are AES-256-GCM with a random nonce, under a key of the
  [keyring](#the-keyring); the cookie's name is part of the
  authenticated data, so one cannot stand in for another, and the
  sealed time must be under 10 minutes old.
- meshi reads cookies only on the host of `publicURL`. On any other
  name, a port-forward for example, it neither sets nor reads them. With
  an `http` `publicURL`, `localhost`, `127.0.0.1` and `[::1]` with its
  port are one host: they are all this machine, and none of them can be
  the name of another site. Without Kubernetes and without an `auth.yaml`
  every port of these names counts, as a tunnel or a container may lead to
  meshi from another one; the [value of the
  page](#over-http-the-value-of-the-page) is what keeps the cookie from
  another program there. Provider sign-ins start at `publicURL` only,
  and a shared token becomes a session there only: its cookie alone would
  open meshi, and every program on this machine that serves on such a name
  gets the cookie.
- A sign-out removes the cookie and ends the session on the server. meshi
  sends no `Clear-Site-Data`.

### Over http: the value of the page

A browser keeps cookies apart by host name and not by port. So with an
`http` `publicURL`, `http://localhost:8080`, every other program that
serves on `localhost` gets meshi's cookies as soon as the browser opens
it. For local users meshi therefore wants a second value beside the
cookie:

- **How it is made.** The value is an HMAC-SHA256 of the session's name
  and its verifier, under a subkey of the [keyring](#the-keyring)
  (`page-value`) of the key that signs the session. So it belongs to one
  session, it is stored nowhere, every replica works it out by itself,
  and it ends with the session and with the key. Whoever has the cookie,
  or may read the `MeshiSession`, cannot make it.
- **How the page gets it.** In the header `X-Meshi-Page` of the answer
  that sets the cookie, and of the one that renews it after a change of
  the password or the app. A page on another port cannot read that
  answer: it is another origin, and meshi sends no CORS headers.
- **Where the page keeps it.** In `sessionStorage`, which a browser keeps
  apart by port, for this tab. A new tab asks the others of the same
  address over a `BroadcastChannel`, which only pages of the same origin
  hear; without an answer it shows the sign-in page.
- **What meshi checks.** Each request with the cookie of a local user's
  session needs the value in `X-Meshi-Page`, event streams included, which
  are checked again while they run. It is compared in constant time.
  Without it, or with a wrong one, the answer is `401
  page_value_required`, recorded as `auth.session.failure`. A wrong value
  counts toward the [throttle](#throttles-and-lockout) of the address,
  once a minute for the same one. The step cookie between the steps of a
  local sign-in needs a value of its own in the same way.
- **What the cookie alone still does.** It ends its session: by a
  sign-out, or by a new sign-in in the same browser. And it lets the
  browser start a [test sign-in](authentication.md#test-sign-in), whose
  result only the page sees. It reads and changes nothing else.
- **What it does not cover.** Sessions of provider users and of shared
  tokens go by the cookie alone, as before. And the value is no help
  against a program that runs as you and reads the browser's own files.

With `https` there is no value and no header: the cookie goes to meshi's
own address only.

### A second factor again

A session lasts for hours, and its cookie can be copied. It must not be
enough for a second administrator, who stays when the session is long over.
So meshi wants a second factor that was shown to it at most
`sessions.codeValidFor` ago (15 minutes; 15 minutes to an hour) before a
role binding is made or changed, a user is made, enabled or reactivated, a
password or a second factor is reset, or a disabled or inactive person of a
provider is deleted, whom the provider can sign in again after that ([who is
asked for what](authentication.md#asking-again-for-the-second-factor)).

- **The ticket.** `POST /api/v1/session/factor` takes a code of the app and
  gives the page a ticket, which it sends with these changes in
  `X-Meshi-Factor`. A sign-in in which a code of the app was part gives one
  with its last answer, and so does the first code of a new app. A recovery
  code gives none.
- **What it holds.** The session, the user with their UID and their
  credential generation, the kind of proof and when it was given and ends.
  It is sealed with AES-256-GCM under a subkey of [the
  keyring](#the-keyring) of its own (`factor-seal`). meshi stores nothing:
  every replica can check it, and it ends with its session, with a change
  of the password or the app, with the user, and with the key. It says
  nothing about what it was fetched for, and is good for each of these
  changes, and for [a terminal](#the-terminal), until it ends.
- **What meshi checks.** That the ticket opens, that it is of this session,
  and that the user, read from the store and not from the cache, is still
  the same with the same credentials and not disabled. Lowering
  `codeValidFor` counts at once also for tickets that are out; raising it
  makes none of them longer.
- **Where the page keeps it.** In its memory. It gives it to other tabs over
  a `BroadcastChannel`, which only pages of the same origin hear. It is in
  no cookie, address, storage, log or event. So a copied cookie is not
  enough, also not together with the [value of the
  page](#over-http-the-value-of-the-page).
- **Guessing** a code here is as hard as at the sign-in: a wrong one counts
  toward the lockout and the throttle of the address, a code works once
  across replicas, a locked user gets no ticket, and a replica takes one
  attempt a second per user. A code that was used already says so (`409
  code_used`) and does not count toward the lockout: only somebody who has
  the session and that very code learns it. It counts toward the throttle.
  And one session gets only as many wrong codes as lock an account: whoever
  has the session of a user-admin could otherwise unlock its user after
  every nine, and go on. After that meshi takes no code in this session any
  more (`too_many_codes`), whoever unlocks. Each replica counts that for
  itself, in memory, so with three replicas it is three times as many, and
  a restart begins anew.
- **A lockout does not end a ticket.** Whoever types wrong passwords could
  otherwise stop an administrator in the middle of their work.
- **People of a provider** get a ticket without a code, in the first 60
  seconds after a sign-in in which the provider showed a second factor
  (`amr`, or an `acr` of `requireACR`), when it has `maxAuthAge`: without
  that it may have answered from its own session. The page fetches it right
  after the sign-in. **The provider may have asked for that factor
  `maxAuthAge` before the sign-in**, so a change can rest on one that is
  `maxAuthAge` plus `codeValidFor` old. Write `15m`; meshi warns in its log
  when `maxAuthAge` is longer than `codeValidFor`. When such a provider is
  gone from `auth.yaml`, its people cannot be asked, and these changes are
  refused to them until they sign in in another way.
- **What it does not cover.** A user-admin without an app, of GitHub or
  Google, of a provider without `maxAuthAge` or that showed no second factor
  goes on as before, as there is nothing to ask for: their session alone is
  enough for these changes. **While [terminals](#the-terminal) are on that ends**:
  a change of access is then worth a shell on every server, and whoever meshi
  cannot ask is refused these changes, people of a provider whose `maxAuthAge`
  is longer than `codeValidFor` among them. **Administration → Settings** says for which of
  your ways to sign in that is so ([the list](ui.md#roles-and-settings)). Set
  up apps for local users, and `maxAuthAge` with `requireMFA` for a provider.
  A cookie of a provider's user that is copied and used in the first 60
  seconds gets a ticket too. Whoever controls the page itself, as by
  cross-site scripting, has what the page has. Unlocking an account asks for
  nothing, so that nobody who is locked out has to wait: whoever has the
  session of a user-admin and also knows the password of an account can unlock
  it after every nine wrong codes at the sign-in, and is slowed down only by
  the throttle of the address and by one attempt a second. The audit log has
  each `auth.unlock`. And kubectl, `auth.yaml` and meshi's commands ask for
  nothing: they have rights of their own
  ([below](#rights-in-meshis-namespace)).

### What the pages say, and to whom

What is missing in a sign-in helps whoever wants to break in. So meshi says
it only to those who may change it, and says no more than it knows:

- **Before the sign-in**: the ways to sign in, and `publicURL`. Nothing of how
  meshi runs, or which accounts there are.
- **Whether the second factor is off, and whom meshi cannot ask again**
  (`GET /api/v1/auth/settings`): people with `access.read`, as the settings
  below their floor.
- **That somebody is the only one who can manage access**: that person.
- **How people get accounts here** (`auth.people` of `GET /api/v1/info`): the
  shared admin token. It names what to change, not how things are, and never a
  flag that this meshi would refuse. The Helm chart has rules that meshi does
  not know: the UI says so. The viewer token gets nothing.
- **How far a phone's clock is off**: whoever confirms a new app at this
  moment. That is the person with that app's secret on the page, and could be
  somebody with a copy of their cookies, who could guess: more codes are nearly
  right than right. So for somebody who is signed in one set-up takes 10 codes
  and no more. Each replica of meshi counts for itself. At the first sign-in
  such a copy gains nothing by it: it can ask for a secret of its own. At any
  other sign-in the answer would tell whoever guesses that a code was nearly
  right, so nothing says it there.

No button and no route turns the second factor off or on.

### The session record

The `MeshiSession` holds who signed in, how (method, provider, groups,
whether a second factor was used), when, from which address, the key
that signs it, and a verifier: the SHA-256 of the cookie's secret. The
secret itself is never stored. A MAC (HMAC-SHA256 under the keyring's
`session-mac` subkey) covers the name and the whole spec, and a second
MAC covers the last activity, which meshi writes at most every 30
seconds. Someone who changes or copies a record through the Kubernetes
API, to lengthen a session or give it other groups, breaks its MAC: the
session is refused with `401 invalid_session` and recorded as
`session.mac_invalid` on every request. The log has a WARNING, `a
session record fails its MAC; it was not written by meshi`, at most once
a minute per replica, with `skipped`, the count of the ones in between.

### Checks on every request

A request with the session cookie, on the host of `publicURL`, passes
when:

1. the value parses, and the record exists: in the cache, or, for a
   session made less than 60 seconds ago on another replica, read from
   the Kubernetes API (at most 20 such reads a second per replica; past
   that `503 auth_unavailable`, never `401`);
2. the secret's SHA-256 is the record's verifier, compared in constant
   time;
3. the record's key is in the keyring, and its MAC holds;
4. neither the idle nor the absolute limit has passed;
5. the user exists with the same UID, is enabled and active, and has
   not changed password or two-factor since (for a session made less
   than 60 seconds ago, a user the cache does not have yet, or has as
   they were before the sign-in, is read from the Kubernetes API, within
   the same limit); for a token session, the token is still the same;
6. a local user's session began with a second factor, where
   `local.mfa.required` asks for one, also when it was turned on after the
   sign-in;
7. with an `http` `publicURL`, a local user's request brings
   [the value of its page](#over-http-the-value-of-the-page).

Otherwise the answer is `401`: `invalid_session` for a value that does
not hold, `session_ended` with a reason (`revoked`, `key_retired`,
`absolute`, `idle`, `user_deleted`, `user_disabled`,
`credentials_changed`, `mfa_required`, `token_rotated`) for a session
that ended, and `page_value_required` for a cookie without its page's
value. Failed cookies count toward the [throttle](#throttles-and-lockout) of
the address, made-up names of recent sessions included.

What cannot be checked (no keyring yet, a cache that does not answer)
is `503 auth_unavailable`. The UI keeps the session and tries again.

### Limits and revocation

| Setting (`api.auth.sessions.`) | Default | Range |
|---|---|---|
| `idleTimeout` | `15m` | `1m`–`8h` |
| `absoluteTimeout` | `8h` | `15m`–`24h` |
| `maxPerUser` | `5` | 1–50; a new session ends the oldest |
| `keyRotationInterval` | `720h` | `24h`–`8760h` |
| `codeValidFor` | `15m` | `15m`–`1h`; how old [a second factor](#a-second-factor-again) may be |

- Only changes and `POST /api/v1/session/activity` count as activity;
  reads, the event stream and `POST /api/v1/session/factor`, which a page
  sends by itself too, do not.
- A token exchanged in the UI makes a session of its own, at most 50
  per token role.
- Sign-out, **End** in the user's list of sessions, **Sign out
  everywhere** for a user, disabling or deleting a user, and a change of
  their credentials end sessions on every replica within about a
  second.
- A new sign-in in the same browser ends the session the browser had
  (`replaced`), also when the provider's answer arrives at another
  replica.
- Event streams are capped: 10 per session, 50 per shared token role,
  50 per client address in auth mode `none`, 500 per replica (`429
  too_many_streams`). A stream checks its session before every event
  and ends with it.

### Local sign-in steps

Name and password, then the code (or its set-up), then a new password
when the current one is temporary or too old. Between the steps the
browser carries the sealed step cookie; a step without it, or with one
older than 10 minutes, is `401 invalid_session`. The code comes before
the password change, so a reset that kept TOTP cannot skip it.

- Passwords: Argon2id (m=19456 KiB, t=2, p=1), or PBKDF2-HMAC-SHA256
  with 600,000 iterations where FIPS-approved algorithms are required.
  At most 4 hashes run at once per replica; a sign-in that waits more
  than 2 seconds gets `503` with `Retry-After: 2`.
- The password policy and its floors from PCI DSS v4.0.1 and NIST SP
  800-63B-4 are in [The password policy](authentication.md#the-password-policy).
  A setting weaker than its floor is accepted with a WARNING and counted
  in `meshi_auth_config_below_floor`.
- TOTP (RFC 6238): SHA-1, 6 digits, 30-second steps, one step of drift,
  a 20-byte seed. The last step used is kept in the user's status, so a
  code works once across replicas.
- 10 recovery codes of 75 random bits each, stored as hashes, each
  usable once.
- **A new app after a recovery code.** A sign-in with a recovery code
  gives the page a ticket, with which it sets up a new app without the
  password and another code, so that the last recovery code is enough.
  The ticket is sealed like a step cookie, and bound to the user, to
  their credentials as they are then, and to this one session. It works
  for 10 minutes and until the credentials change, which the new app does
  itself. It is only in the answer to the page, which keeps it in its
  tab, and never in a cookie: a taken session cookie is not enough. A
  used code cannot be used again, also not by a request that is sent
  twice or to two replicas at once. **What this changes:** whoever has the
  password and one recovery code can put an app of their own in place of
  the user's. Without the ticket it took two codes. Every other session of
  the user ends with it, the old app stops working, and the audit log has
  `auth.recovery_code.used`, `auth.mfa.enrollment.started` and
  `auth.mfa.enrolled` with `after: recovery_code`.
- **An app that is replaced in the account menu** needs the password and
  a code of the old app or a recovery code. Wrong ones count toward the
  lockout, as at a sign-in.
- **A reset of the second factor by somebody else** always gives a new
  temporary password too. Otherwise the old password, which may be the
  reason for the reset, would be enough to set up an app.
- A dummy hash is checked for unknown names, provider users, locked
  users and users without a password, so they take as long as a wrong
  password.
- Once the password is right, meshi reads the user from the Kubernetes
  API, not from its cache, and so does every later step: a reset, a
  lockout or a disable made a moment ago on another replica counts. A
  reset or a disable between the last check and the end of the sign-in
  makes it start again (`401 invalid_session`). So does any other change
  of the user's credentials between two steps, such as a recovery code
  that was used in another sign-in: each step goes by the very
  credentials that the one before it read or wrote.

### Provider sign-in

The browser goes to the provider with `state`, `nonce` and PKCE (S256),
which the sealed login cookie keeps. On the way back meshi checks the
cookie, the provider, `state` and `iss`; redeems the code; verifies the
ID token (signature, issuer, audience, expiry, `nonce`, `azp`, `iat`,
and `auth_time` with `maxAuthAge`, `amr` with `requireMFA`, `acr` with
`requireACR`), userinfo when it reads it (`sub` equal to the ID
token's; for a signed answer, `iss` the issuer and `aud` naming meshi's
client ID when they are there) and the provider's own claims; and
applies the restrictions. [What meshi checks](authentication.md#what-meshi-checks)
lists every check. meshi keeps no provider token: the session holds the
groups read at sign-in, and GitHub's token is revoked after use. A start
from another site (`Sec-Fetch-Site` other than `same-origin` or `none`)
is sent to the sign-in page instead, so another site cannot sign a
person in silently.

## Cross-site requests

A page on another site can make the browser send requests to meshi, and
the browser adds cookies, whether meshi's own or a proxy's in front of
it. meshi refuses such requests when they change something (every
method but `GET`, `HEAD` and `OPTIONS`), on every path, sign-in and
sign-out included:

- **The origin check** (Go's `http.CrossOriginProtection`) refuses a
  request whose `Sec-Fetch-Site` is neither `same-origin` nor `none`
  (`same-site` too: a sibling host name is another origin), or, from
  browsers without that header, whose `Origin` is not the request's
  host. The origin of `publicURL` is trusted, so a proxy that rewrites
  `Host` does not break the UI. Refused with `403 forbidden`.
- **The CSRF header.** The request must carry `X-Meshi-CSRF: 1`, unless
  meshi is in auth mode `token` and the request has an `Authorization`
  header (a bearer token's request, whose cookies are not read). A page
  on another origin cannot add the header without a CORS preflight,
  and meshi answers none. In auth mode `none` the header is required on
  every change, `Authorization` or not, since the proxy may add
  `Authorization` to a browser's requests too. Refused with `403
  csrf_header_missing`.

Bodies are JSON only. Reads are not refused, but meshi sends no CORS
headers, so a page on another origin cannot read the answers, and the
CSP and `X-Frame-Options` below keep it from framing the UI. Every
refusal is recorded as `access.denied`: the first 10 per address and
minute one by one, the rest with their count.

Scripts with a bearer token need nothing more. Scripts in auth mode
`none` add `-H 'X-Meshi-CSRF: 1'`.

## The Host check

meshi answers only the host names it knows: those of `--allowed-hosts`
and the host of `publicURL`. The chart fills `--allowed-hosts` with the
Service's names, `localhost`, `127.0.0.1`, `::1`, the Ingress hosts and
`api.allowedHosts`. A request for another name gets `421
misdirected_host`. This stops DNS rebinding, where a web page makes the
browser send requests to meshi under the page's own host name.
`/healthz` and `/readyz` are not checked, since the kubelet asks by
address. An empty `--allowed-hosts`, possible only without the chart,
turns the check off.

## Throttles and lockout

| Throttle | Limit | Kept | Answer |
|---|---|---|---|
| Failed authentications per client address: bearer tokens, session cookies, passwords, codes | `api.auth.throttle.failuresPerAddress` (30, from 5 to 1000) in 10 minutes; an IPv6 address counts with its /64, one in the well-known NAT64 prefix `64:ff9b::/96` as its IPv4 address | in each replica's memory | `429 too_many_failures` with `Retry-After` |
| Password attempts per user name, known or not | 1 a second | in each replica's memory | `429 too_many_failures` |
| Provider sign-in starts per client address | 30 a minute; an IPv6 address counts with its /64, one in the well-known NAT64 prefix `64:ff9b::/96` as its IPv4 address | in each replica's memory | back to the sign-in page with `too_many_failures` |
| Lockout of a local user | `local.lockout.attempts` (10) failures, then locked for `local.lockout.duration` (30 minutes) | in the user's status, shared by every replica | the same answer as a wrong password |

- Requests with a working token or session are not throttled: the
  throttle slows guessing, it does not lock out people who hold a
  working credential.
- The client address is the connection's peer, or, when the peer is in
  `api.trustedProxies`, the right-most address in `X-Forwarded-For`
  that is not a trusted proxy. Behind an Ingress without
  `trustedProxies`, every client is the Ingress controller's address and
  shares its throttle: set `api.trustedProxies` to the controller's
  pods.
- A network's own NAT64 prefix, such as `64:ff9b:1::/48`, counts by /64
  like any IPv6 address, so its IPv4 clients can share a throttle.
- A lockout does not end running sessions, and the count goes back to
  0 only after a complete sign-in. A user-admin unlocks early (with a
  reason), and so does a reset through Kubernetes or with `meshi user
  reset-password`.
- Throttled addresses are recorded as `auth.throttled`, lockouts as
  `auth.lockout`, and both are counted (`meshi_auth_throttled_total`
  with `kind` `address`, `user` or `provider_start`,
  `meshi_auth_lockouts_total`).

## The keyring

The keyring is the Secret `meshi-auth-keyring` in `meshi-system`, key
`keys`: at most three random keys of 32 bytes, named `k-<ULID>`. meshi
derives a subkey per purpose from each key with HKDF-SHA256: the MACs of
session records and of their activity, the sealed login and step
cookies, [the values of pages](#over-http-the-value-of-the-page), [the
tickets of a second factor](#a-second-factor-again), the
fingerprints of shared tokens in token sessions, and the hash of unknown
names in the audit log.

- **Across replicas.** Every replica reads the keyring again every 30
  seconds when it changed, and at once (at most once a second) when it
  meets a key it does not know. The first replica that finds no keyring
  makes one (`keyring.created`).
- **Rotation.** The leader adds a key every
  `sessions.keyRotationInterval` (30 days), and the oldest of three
  leaves (`keyring.rotated`). A new key is used only 90 seconds after it
  was made, so every replica knows it first. Sessions signed with a
  retired key end (`key_retired`); with the defaults, no session lives
  that long.
- **After a leak.** Delete the Secret, and the sessions: every replica
  makes or reads a new keyring and everyone is signed out. Without
  Kubernetes, `meshi keyring rotate` does both
  ([Rotating the keyring](authentication.md#rotating-the-keyring)).
- **When the store does not answer**, the keyring stays in memory and
  nobody is signed out. A replica that never read one answers `503
  auth_unavailable`.
- `meshi_auth_keyring_newest_key_age_seconds` and
  `meshi_auth_keyring_stale_seconds` show its age and how long a replica
  has not been able to read it.

## The audit log

meshi writes one JSON line per event to its stderr, from the logger
named `audit`, always, in auth mode `none` too, and whatever
`--zap-log-level` says:

```json
{"level":"info","logger":"audit","msg":"auth.login.success","time":"2026-12-12T09:14:03Z","event":"auth.login.success","outcome":"success","actor":{"name":"user:alice","kind":"User","method":"oidc","provider":"corp","session":"s-01jf2k8q3v6zq3m0c1n9w4t7xb"},"source":{"address":"203.0.113.7"},"requestID":"4f1c9a7e2b6d8035"}
```

Every event has `time` (UTC), `event`, `outcome`, `actor` (name, kind,
method, provider, session), `source` (the client address), the
`requestID` that error pages show, and where it applies `target` (kind,
namespace, name), `reason` (a code, the reason a person gave, or a
command's name) and `details`. Events that meshi records by itself
(`operation.*`, `account.key.registered`, `database.changes-lost`) have no
`source` and no `requestID`: no request of a client made them. Collect the lines with
your log pipeline (`logger` is `audit`) and keep them where meshi's
administrators cannot change them.

### Events

| Events | Recorded when |
|---|---|
| `audit.started`, `audit.stopping` | meshi starts and stops |
| `auth.login.success`, `auth.login.failure` | a sign-in, with method, provider and reason code |
| `auth.mfa.success`, `auth.mfa.failure`, `auth.recovery_code.used` | the code step of a local sign-in. The first two also when meshi [asked again](#a-second-factor-again): then the actor is the person with their session, and `details` says what for (`for`, `host`), as the page gave it |
| `auth.mfa.enrollment.started` | a person began to set up a new app right after a sign-in with a recovery code (`after: recovery_code` in `details`), or was refused |
| `auth.mfa.enrolled`, `auth.mfa.reset`, `auth.recovery_codes.renewed`, `auth.password.changed`, `auth.password.reset` | credentials changed, with the reason a person gave; `auth.mfa.enrolled` has `after: recovery_code` where the app was set up after one |
| `auth.lockout`, `auth.unlock` | a local user locked and unlocked |
| `auth.token.failure`, `auth.session.failure` | a bearer token or session cookie that failed: the first 10 per address and minute one by one, the rest with their count |
| `auth.tokens.changed` | a token file appeared, changed, went away or was refused |
| `auth.token.rotated` | `meshi token rotate` made a new shared token, with the role |
| `auth.token.session` | a token exchanged for a UI session |
| `auth.throttled` | the first refusal of an address per window, then the count |
| `auth.unavailable` | the keyring or a user's Secret could not be read, once a minute while it lasts |
| `auth.provider.tested` | a test sign-in by a user-admin |
| `auth.identity_conflict` | a provider sign-in whose user name was taken |
| `auth.config.loaded`, `auth.config.rejected` | `auth.yaml` read, with its SHA-256 and the settings below their floor; without a file, the [built-in settings](install.md#sign-in-for-people), with a second factor or without |
| `auth.external-change` | a user or binding changed outside meshi's API, with the field manager |
| `session.created`, `session.ended`, `session.mac_invalid` | sessions, with the reason they ended |
| `user.created`, `user.updated`, `user.deleted`, `user.disabled`, `user.enabled`, `user.deactivated`, `user.reactivated` | users |
| `binding.created`, `binding.updated`, `binding.deleted` | role bindings, before and after |
| `keyring.created`, `keyring.rotated`, `keyring.replaced` | the keyring, with key IDs only; `keyring.replaced` is `meshi keyring rotate`, which ends every session |
| `secret.set` | `meshi secret set` wrote a value into a Secret of meshi's namespace: the Secret and the key, never the value |
| `account.key.registered` | a sync [registered the public half of an account's key](#what-meshi-leaves-at-the-isp) at the ISP, with its name there and its fingerprint; the actor is `meshi:account-controller` |
| `host.key.forgotten` | `meshi host forget-key` removed a server's recorded SSH host keys, with their fingerprints |
| `database.key.added`, `database.key.rotated`, `database.key.forgotten`, `database.restored` | on a PostgreSQL server, a new key that nothing uses yet; a new key for [meshi's database](#meshis-database), with key IDs only; the secrets of a lost key deleted, with how many and where the database until then is kept; a backup put in its place, with the same |
| `database.changes-lost` | the database on a PostgreSQL server [may lack its last changes](install.md#when-another-server-takes-over): another server has taken over, or a backup was put back. One line for each loss, from the one process that noticed it first, with the actor `meshi:database`; `details` says when (`lostAt`), why (`message`) and, if the database knows it, when the last change was that is not lost (`lastChangeAt`) |
| `bootstrap.created`, `bootstrap.used`, `bootstrap.expired` | the first administrator's password |
| `access.denied` | every `403`, and every `404` for a namespace the person cannot read |
| `disks.decided`, `disks.decision-removed` | a decision about a server's disks saved or taken back through the API, with the person as the actor, or by a release (`disks=free`, `disks=ask`), recorded by the host controller with the actor `meshi:host-controller`, `operationID` and `requestedBy` ([deciding about the disks](#deciding-about-the-disks)); or by the account's rule for [new servers](#new-servers-that-meshi-restarts), with that actor, `source` `Policy`, `requestedBy` `meshi` and the `reason` `new server` |
| `api.write` | every change to accounts, hosts and OS profiles, done or not (an allowed check of a profile, `?dryRun=true`, changes nothing and leaves none, and a profile's event does not hold its YAML); for a host action, its `action`, `force` and `params` in `details`; for a cancel, the operation's `id` and `action`; for a host's own login, what it does to it (`login`: `set`, `replaced`, `removed`) and the new one's kind, user, port and host key (`loginAuth`, `loginUser`, `loginPort`, `hostKey`; never the password or the key); for an account, what it did to the inspection's key and password (`sshKey`: `set`, `generated`, `replaced`, `rotated`, `removed`; `password`: `set`, `replaced`, `removed`; never a value), whether it turned its acquisition `on` or `off` (`acquisition`) and the registration of its key at the ISP (`registerKey`), what [the three settings of the rescue system](#servers-that-wait-in-the-rescue-system) are and were (`rescueRequired` and `rescueRequiredBefore`: `on`, `off` or `not answered`; `trustFirstHostKey` and `trustFirstHostKeyBefore`, `newServers` and `newServersBefore`: `on` or `off`), `force` for another key while servers still let the old one in, and `account` when it is created with inspection settings |
| `host.claimed`, `host.consumer-gone` | a [machine of a cluster](#clusters-and-who-may-take-servers) took a host, with the machine as `consumer`; and the machine of a claimed host is gone, with the `reason`, each time that meshi finds it. Nothing is done to the server then. The actor is `meshi:cluster-machines` |
| `giveback.ordered`, `giveback.ended`, `giveback.given-up` | a claimed host is [to be given back](#a-server-that-a-cluster-gives-back), as the host controller first sees the order, with whose claim it is, whether its disks are to be erased, and who the order says it is from (`by`, which nobody checks: who wrote it is in the Kubernetes audit log); the claim ended, with what became of the disks; and before that, that a person gave up. The actor is `meshi:host-controller` |
| `api.read` | every read, with `api.auth.audit.reads: true` only |
| `shell.opened`, `shell.closed` | [a terminal](#the-terminal) on a server opened, or did not, and why; and one that was open ended, and why. With the person, their session, the user, address and host key, whether they had to confirm that key now, what meshi logged in with (a key's fingerprint, or `password`), its own address and port of the connection, how long it was open and how many bytes went each way. Never what was typed or shown |
| `operation.succeeded`, `operation.failed`, `operation.cancelled` | an operation on a host ended (`cancelled`: it was cancelled, or a waiting request was withdrawn), recorded by the host controller with the actor `meshi:host-controller` (kind `System`), never the requester, as a kubectl request's `requestedBy` is not checked. `details` has `action`, `operationID`, `requestedBy`, `force`, `params` as JSON, the `reason` of a move that meshi asked for by itself (`restarted` or `new server`), the `message` cut to 256 characters and, for an operation of several steps, the `step` it ended at and the `cleanup`'s result, for an `acquire-rescue` where it was to leave the server (`then`: `back` or `wait`), whether it was allowed to reset a server that did not shut down (`hard`) and, once the server was started into the rescue system, how its own system ended (`clean`: `true` where it shut down and the ISP said that the server was off, `false` where meshi cut it off while it ran; absent where nobody knows, as of a server that was off before), and `login` (`removed`) where the host's own login was removed as it ended. Recorded exactly when the host's history gets the entry: not for meshi's own `refresh` and `inspect` that went through, nor for its own `acquire` that was no longer due, and once for automatic failures that repeat. |

[meshi's commands](reference.md#commands) record what they change with
the actor `os:<user>` (kind `OSUser`), the operating system's user who ran
them. A running meshi has that name from the system, on Linux and macOS,
and not from the command. With `sudo -u meshi` that user is `meshi`, and
`sudoUser` in the actor has the person's name. sudo tells it to the
command, and whoever may run commands could write another one there: what
counts is sudo's own log. The `reason` is what `--reason` gives, else the
command's name. They share the events of the API where it has the
same change: `auth.password.reset`, `auth.mfa.reset`, `user.enabled`,
`user.reactivated`, and one `session.ended` for each session that ends
with the keyring. While meshi is stopped the lines are on the standard
error of the command.

### What is never recorded

- No password, code, recovery code, token, cookie value, client secret
  or provider token is in an event; the keyring's keys appear by ID
  only. A test seeds secrets through every sign-in path and searches
  logs, audit lines, answers and objects for them.
- A user name that matches no user is recorded as `hmac:` and 16 hex
  digits (HMAC-SHA256 under the keyring's `audit-name` subkey), because
  people type their password into the name field by mistake. The same
  mistyped name gives the same hash, so repeated attempts can be
  grouped.
- The source is the client address only. meshi does not read or record
  the header in which browsers name themselves, neither in the audit
  log nor in the session's record.
- Request logs carry the path, never the query.
- Nothing that was typed into [a terminal](#the-terminal) or shown there is in an
  event, a log or an object, only the number of bytes. What somebody did on a
  server is in that server's own logs, if anywhere.

When meshi cannot write an event, it counts it in
`meshi_audit_write_errors_total` and goes on serving: alert on that
metric.

### PCI DSS v4.0.1 requirement 10.2

| Requirement | What meshi records |
|---|---|
| 10.2.1.1 individual user access to cardholder data | meshi holds no cardholder data. With `audit.reads`, every read is recorded |
| 10.2.1.2 actions by anyone with administrative access | every write (`api.write`), every change of users and bindings, every terminal (`shell.opened`, `shell.closed`), with the person; not what they did in the terminal. Reads only with `audit.reads: true`; set it where an assessor asks for reads too |
| 10.2.1.3 access to audit logs | outside meshi: your log system |
| 10.2.1.4 invalid logical access attempts | `auth.login.failure`, `auth.mfa.failure`, `auth.token.failure`, `auth.session.failure`, `access.denied`, `session.mac_invalid`. Past the first 10 a minute per address, failures are recorded as a count with address and minute, which may not be detail enough for every assessor |
| 10.2.1.5 changes to identification and authentication credentials | `user.*`, `binding.*`, `auth.password.*`, `auth.mfa.*`, `keyring.*`, `auth.tokens.changed`, `auth.config.loaded` |
| 10.2.1.6 initialization, stopping or pausing of the audit logs | `audit.started`, `audit.stopping` |
| 10.2.1.7 creation and deletion of system-level objects | accounts, hosts and OS profiles (`api.write`), users, bindings, the keyring |
| 10.2.2 user, type of event, date and time, success or failure, origin, affected component | `actor`, `event`, `time`, `outcome`, `source`, `target` in every event |

## Behind an authenticating proxy

`--auth-mode none` turns authentication off: every request is
`admin`'s, and `GET /api/v1/info` answers `"authMode": "none"`. Use it
**only** behind a proxy that authenticates people (single sign-on), and
make sure nothing but that proxy can reach meshi. Without the second
part, any pod in the cluster can call meshi's Service as admin. The
chart holds you to it: with `api.auth.mode: none` it refuses to render
unless `networkPolicy.enabled` is set and `networkPolicy.apiFrom` names
who may reach the API port (your proxy), or you set
`api.auth.allowUnrestrictedNone: true` because something else (a
service mesh's policy) limits who reaches meshi. The chart also refuses
`publicURL` in this mode.

- Everyone the proxy lets through is admin: there is no viewer in this
  mode, so restrict the proxy to the people who may operate servers.
- `api.auth.proxyUserHeader` names the header in which the proxy names
  the person. meshi reads it only from addresses in
  `api.trustedProxies` and records the person as `proxy:<name>` in the
  audit log and in `requestedBy`; it gives no role. Without it, every
  request is `anonymous` in the audit log.
- Every change needs `X-Meshi-CSRF: 1`, so a proxy's cookie cannot be
  used from another site, sibling host names included.
- Do not port-forward to meshi in this mode: a port-forward skips the
  proxy, and while it runs every program on your machine, and any web
  page open in your browser that gets past the [Host check](#the-host-check),
  can act as admin. The chart's notes say to open the UI through the
  proxy.

[Auth mode none behind oauth2-proxy](authentication.md#auth-mode-none-behind-oauth2-proxy)
has the set-up with oauth2-proxy. You can also keep token mode behind a
proxy: the proxy decides who reaches meshi, the token or the session
what they may do. Then the proxy must pass the browser's `Authorization` header to
meshi unchanged, or none at all.

## TLS

meshi serves plain HTTP on `--api-bind-address` (`:8080`). Bearer
tokens, session cookies, passwords and, when you add accounts, ISP
credentials and SSH private keys travel in its requests, so never
expose it without TLS:

- **port-forward** (`kubectl -n meshi-system port-forward svc/meshi
  8080:80`) is fine: the connection runs through the Kubernetes API
  server's TLS.
- **An Ingress** terminates TLS for everyone else, with a certificate
  from cert-manager or your own. With an `https` `publicURL`, meshi
  sends `Strict-Transport-Security: max-age=31536000` on the answers for
  that host (not for the Service's names, which are plain HTTP inside
  the cluster).
- **Without Kubernetes** meshi listens on `127.0.0.1` only. Told to
  listen in the network, a new meshi begins with the shared tokens and says
  at each start that there is no second factor, and why: it takes no
  password over `http` from another machine ([in the
  network](install.md#in-the-network-without-https)). Reach it
  from another machine through an SSH tunnel, or through a web server
  with TLS in front of it on the same machine. With Docker Compose,
  `compose.https.yaml` has that web server
  ([how](install.md#docker-compose-with-https)). meshi has no port on the
  machine there, so nobody reaches it from the network but through the web
  server. This takes Docker Engine 28 or later: with an older one, a
  machine in the same network can reach the container itself ([what to
  do](install.md#with-docker-compose)). Every program of the machine can
  with any version: it finds the container at its address, without TLS.
  meshi believes the web server alone when it names the address of a
  client, so such a program has the machine's own address in the audit log
  and for the limits on failed sign-ins.
- Inside the cluster, from the Ingress controller to meshi, traffic is
  plain HTTP. Use your service mesh's mutual TLS if your policy asks
  for encryption there too.

Serve meshi at the root of a host name of its own
(`https://meshi.example.com/`), not under a path of another
application: the UI's files are served from `/`, the `__Host-` cookies
need `Path=/`, and a host name of its own keeps other applications'
scripts away from the UI. [Installation](install.md) shows the Ingress.

## Browser security headers

Every answer carries:

| Header | Effect |
|---|---|
| `Content-Security-Policy: default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'` | The UI runs only scripts from meshi itself (no inline or third-party scripts), talks only to its own origin, and cannot be embedded in another page. |
| `X-Frame-Options: DENY` | No framing, for browsers that ignore `frame-ancestors`. |
| `X-Content-Type-Options: nosniff` | Files are used only as the type they are served as. |
| `Referrer-Policy: no-referrer` | Links out of the UI, such as the footer's to GitHub, do not reveal meshi's address; the callback's query does not travel on. |
| `Cache-Control: no-store` (`/api`, `/auth`, `/healthz`, `/readyz`) | Answers are not kept by browsers or proxies. |
| `Strict-Transport-Security: max-age=31536000` (the host of an `https` `publicURL`) | Browsers use https only for that host. |

The UI's hashed assets (`/assets/`) are cached for long, `index.html`
is revalidated on every load. The server gives a request 10 seconds for
its headers and refuses headers over 64 KiB, and closes idle
connections after 2 minutes.

## Kubernetes RBAC

### What meshi's ServiceAccount may do

The chart grants meshi what its controllers and its API need, and no
more:

| API group | Resources | Verbs | Why |
|---|---|---|---|
| `infrastructure.cluster.x-k8s.io` | `meshiaccounts`, `meshihosts`, `meshihostdisks`, `meshiosprofiles` | get, list, watch, create, update, patch, delete | The sync worker creates and updates hosts; the host controller makes and deletes what it saw on their disks; the API creates, changes and deletes accounts, hosts and OS profiles, writes the decision about a server's disks (`spec.decision` of a `MeshiHostDisks`), and makes the object for a decision without a look. |
| `infrastructure.cluster.x-k8s.io` | `meshiaccounts/status`, `meshihosts/status`, `meshihostdisks/status`, `meshiosprofiles/status` | get, update, patch | Syncs, operations, inspections, looks at the disks and checks of profiles write status. |
| `infrastructure.cluster.x-k8s.io` | `meshiaccounts/finalizers`, `meshihosts/finalizers` | update | Making an account the owner of its hosts, and a host the owner of its `MeshiHostDisks` (owner references that block the owner's deletion until they are gone). |
| `""` | `secrets` | get, create, update, patch, delete | Read the credentials and SSH key Secrets the accounts name, the login Secrets of the hosts and the machine configurations of their installs; create, rotate and delete the Secrets the API manages. |
| `""`, `events.k8s.io` | `events` | create, patch | Events about accounts, hosts and operations, and about its leader election. |
| `coordination.k8s.io` | `leases` | get, list, watch, create, update, patch, delete | Leader election, in `meshi-system`. |
| `cluster.x-k8s.io`, `controlplane.cluster.x-k8s.io`, `infrastructure.cluster.x-k8s.io`, `""` | `clusters` and `machines`; `machinedeployments`, `machinesets` and `taloscontrolplanes`; `meshiclusters` and `meshimachines`; `namespaces` and `secrets` | read; get by name; read and patch, of `meshiclusters` only the status; get by name | [Clusters](#clusters-and-who-may-take-servers), only with `clusters.namespaces`. meshi makes and deletes nothing there. [All of them](helm.md#rights) |
| `auth.meshi.zhurko.de` | `meshiusers`, `meshirolebindings`, `meshisessions` (and their status, and users' finalizers) | get, list, watch, create, update, patch, delete | Sign-in, in `meshi-system` only, with the Role `meshi-auth`; only when sessions can be on |
| `""` | `secrets` in `meshi-system` | get, create, update, patch, delete | The keyring, local users' credentials, the bootstrap and reset passwords, client secrets; in the Role `meshi-auth` |

`helm get manifest meshi -n meshi-system` shows the exact roles.

**Secrets.** meshi reads a Secret only by name, when an account or
`auth.yaml` names it, when it is a host's `<host>-login` or
`<host>-install`, or when a `Machine` in a namespace listed for clusters
names it as its bootstrap data, and never lists or watches Secrets: its cache holds
none. But the right to `get` Secrets is a right to read any Secret it can
name. Where the chart grants it cluster-wide, whoever can act as
meshi's ServiceAccount can read every Secret in the cluster. So:

- Treat `meshi-system` as a privileged namespace: only meshi's
  administrators may create pods there, exec into them or read Secrets
  there.
- Restrict meshi to the namespaces that hold accounts (next section).
- Enable encryption at rest for Secrets in your cluster; meshi's
  Secrets are ordinary Secrets.

### Restricting meshi to namespaces

`--watch-namespaces=infra,team-a` makes meshi watch those namespaces
only: accounts, hosts and OS profiles elsewhere are invisible to its
controllers and its API. Keep accounts in few, dedicated namespaces, not
in the namespaces of applications.

The flag narrows what meshi looks at, not what its ServiceAccount may
do: rights come from RBAC. To narrow those as well, grant meshi's rules
with a Role and RoleBinding in each watched namespace (and the lease
rule in `meshi-system`) instead of a ClusterRole. The [chart's
values](../charts/meshi/README.md) say what the chart does: with
`watchNamespaces` and `rbac.scope: auto`, it makes those Roles by
itself. The API, too, keeps to the watched namespaces: reads elsewhere
find nothing, and changes, deletions, syncs and actions on objects there
answer `404`. Role bindings narrow it further, per person.

By default meshi keeps its accounts, hosts and OS profiles in one
namespace (`--default-namespace`), and the UI leaves namespaces out while they
are all there ([install](install.md#one-namespace-or-several)). That
is presentation only, not a boundary: meshi still watches every
namespace, and an account that someone creates in another namespace
is served. To make the one namespace a boundary, watch only it:

```yaml
defaultNamespace: infra
watchNamespaces: [infra]
```

The chart then grants meshi's rules for accounts, hosts, OS profiles
and Secrets with a Role in `infra` alone.

The chart grants these rights to the ServiceAccount it makes, or, with
`serviceAccount.create: false`, to the one `serviceAccount.name` names;
it refuses to render without a name rather than grant meshi's rights,
Secrets included, to the namespace's `default` ServiceAccount.

### What rights on meshi's objects mean

Rights on meshi's objects are rights on your servers. Grant them as
such:

| A user who may | can |
|---|---|
| `get`, `list` `meshihosts`, `meshiaccounts` | read the inventory and the accounts' settings (not their credentials) |
| `get`, `list` `meshihostdisks` | read what is on the servers' disks: volumes, labels, mount points, systems, sizes; the installer's plan of an install that keeps the data (`status.lastCheck.plan`), with folders of the old system and their sizes; after an `inspect` with `folders`, also the names of the 64 largest folders on each system's root, home folders and so user names among them, which the API shows only to people with `hosts.install` |
| `patch` `meshihostdisks/status` | change what the host page and the API show of a server's disks, until the next look, and so what a decision is made from: a forged look can make a server's disks look empty, and the server free to be erased; set `status.written`: where the decision is marked as used by an install that ended (one that may have half-written the disks), the next install with that decision counts the disks and partition tables named there as that install's leftovers, and does not compare them with the decision before its first write; set `status.written.run` (ump's checkpoint of that install, with the host key of its rescue system): the next install with that decision that keeps the data goes on in the system that shows that key at the server's address, without a look, a shutdown, a restart or a new rescue image before it, and otherwise takes the keys named there for the server's own when it shuts the server down, and the administrator named there for the one to log in as; change or remove `status.claimed`, the record of the disks that a cluster took: who may also patch `meshihosts` can so have meshi [erase the disks](#a-server-that-a-cluster-gives-back) that they name there, on any server that they claim and order back |
| `create`, `patch`, `update` `meshihostdisks` | write or remove the decision about a server's disks (`spec.decision`), and with `create` write one for a host that has no `MeshiHostDisks` yet: allow the loss of anything on it, for others too (`free`), without the typed name the API asks for and without a trace in meshi's audit log. The next install on that server writes by it |
| `get`, `list` `meshiosprofiles` | read the OS profiles of your own whole, their scripts included |
| `patch`, `update` `meshihosts` | request any operation by annotating a host, power operations on claimed hosts included (with `force`), `set-rdns`, `acquire-rescue` and `install` (not on a server left alone while its hold is there, nor on a claimed host, but for an `install` of Talos in the name of the machine that `spec.consumerRef` names, which they can write too: so they can have [a claimed host installed](hosts.md#installing-a-claimed-host)), past meshi's own permissions and without the host's name to confirm, an install too within what the decision about the disks allows; hold and release a host, whoever held it, by annotation or, without a trace in meshi's audit log, in its `spec.hold`; archive a host, which takes it out of the counts and out of its account's ownership; claim an `Available` host, or end a claim; order a claimed host back (`spec.giveBack`), which stops its cluster's system and erases the [disks that the cluster took](#a-server-that-a-cluster-gives-back); remove a [host's own login](#a-login-of-the-servers-own), or break it by changing it, but not redirect its password or key: the login's Secret names the user, the port and the host key it is for; have meshi log in to a host with the account's key as another user and on another port |
| `patch` `meshihosts/status` | set or clear a host's address and recorded SSH host key, which [a terminal](#the-terminal) goes to as well (who may also patch `meshihosts` can write the annotation `meshi.zhurko.de/terminal-login`, and then nobody is asked to compare that key): the next inspection or acquisition goes to the server and key they choose, and for an account with a password it sends that server the password, without `passwordToNewHostKey` (a password of the [host's own login](#a-login-of-the-servers-own) still goes only to the host key that somebody confirmed in its `spec`); set the condition `Acquired`, and so make a host `Available` that meshi ruled out, or `InRescue`, until meshi writes the host again; set `status.disks`: clear its `gate`, or set its `word` to `Blank` until the next look, and so make a host that waits for a decision about its disks `Available`, its disks counted as free to be erased (`DisksFree` `True`); write or change `status.waiting`, and so have meshi log in as `root`, with the account's key, to the address and the host key they choose, there and in every `inspect`, `acquire` and look before an install, and have the host say that a server waits in the rescue system that does not; and so send an [install that erases](hosts.md#an-install-on-a-server-that-waits), which somebody asks for, to that address: meshi loads ump's rescue system on the machine there, gives it the installer's specification (the OS profile resolved, with the hostname and the public key of the account; for Talos also the [machine configuration](#the-machine-configuration-of-talos), which holds the cluster's keys), and has it write that machine's disks where they pass the comparison with the decision; the host then says that the system is installed, and its own server was not touched; write an operation under way (`status.lastOperation`), whose cleanup meshi then runs: so they can have meshi reset a server or switch it off, a claimed one too, without a request and past meshi's own permissions |
| `patch` `meshiaccounts/status` | set an account's `status.ssh` to a public key of their own: the card and the API show it as the account's key until the account controller reads the key again (at the account's next reconcile; a paused account's only when it is changed or resumed). The API works the fingerprints out of that key itself, shows only a single key, and never marks one made by meshi that the account's annotation does not name, so the fingerprint shown is that of their key. Whoever puts that key into `authorized_keys` lets them in; [check a key against its Secret](accounts.md#2-authorize-it-on-the-servers) before you do. |
| `create`, `update` `meshiaccounts` | make meshi read any Secret of the namespace by name (except meshi's own), use it as ISP credentials or as an SSH key or password, and inspect servers with it: as `passwordRef`, any Secret with a `password` key, whose value meshi sends in clear to the servers the account inspects (meshi refuses one that an account of the namespace names as its credentials, and one that it made for a host: with [its own login](#a-login-of-the-servers-own), or with the [machine configuration](#the-machine-configuration-of-talos) of an install); let the password go to servers whose host key meshi has not recorded, and trust the first host key of a Hetzner Cloud rescue system (`passwordToNewHostKey`), or only the latter (`acquisition.rescue.trustFirstHostKey`); turn acquisition on, which has meshi log in to every new host by itself, or off, which makes every host that waits or is ruled out `Available`; have the hosts be `Available` only while their servers wait in the rescue system (`acquisition.rescue.required`), or no longer, which makes hosts `Available` whose servers run something; have meshi restart [new servers](#new-servers-that-meshi-restarts) of the account into the rescue system, whose fresh systems may be erased then (`acquisition.rescue.newServers`), for which the API wants `hosts.install`; have the public half of the key registered at the ISP (`registerKey`). None of it is in meshi's audit log, which has the changes in the UI and with the API |
| `create`, `update` `secrets` in an account's namespace | change where meshi sends that account's requests ([the `url` setting](#the-url-setting-and-outbound-requests)), and what meshi logs in to a host with that has a login of its own; who may also annotate `meshihosts` chooses with the Secret `<host>-install` what a server becomes that Talos is installed on, and which cluster it joins |
| `delete` `meshiaccounts` | remove an account and all its hosts from the inventory |
| `create`, `update` `meshiosprofiles` | write OS profiles for the hosts of the namespace: users with sudo, their keys, and scripts that run as root before the first boot of every server installed with them; give this right only to people who may log in to the namespace's servers as root |
| `patch` `meshiosprofiles/status` | change what the lists show of a profile, such as whether it is valid, until meshi checks it again |
| `get` `secrets` in `meshi-system` | read the API tokens, the keyring, password hashes, TOTP seeds and temporary passwords |
| create pods or `pods/exec` in `meshi-system` | act as meshi's ServiceAccount |

Give create and update rights on `MeshiAccount` objects only to people
who may read the namespace's Secrets anyway. A read-only role for the
inventory:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: meshi-inventory-reader
rules:
  - apiGroups: ["infrastructure.cluster.x-k8s.io"]
    resources: ["meshiaccounts", "meshihosts", "meshihostdisks", "meshiosprofiles"]
    verbs: ["get", "list", "watch"]
```

### Clusters and who may take servers

meshi looks after clusters only in the namespaces that
`--cluster-namespaces` lists (`clusters.namespaces` of the chart,
`MESHI_CLUSTER_NAMESPACES` with clusterctl), by default in none ([list a
namespace](cluster-api.md#list-a-namespace)). There a [machine takes a free
server](cluster-api.md#7-clusters-on-your-servers), has it written over, and gives it
back erased, and no person is asked. So list a namespace with care:

- **Whoever may create a `MeshiMachine` in a listed namespace may take every
  free server that a selector finds.** So may whoever creates a
  `MeshiMachineTemplate` and something of Cluster API that uses it. A
  `MeshiMachine` alone takes nothing: meshi waits for a `Machine` of Cluster API that
  owns it, but cannot tell who made that. They decide what the server
  becomes as well: the machine configuration is a Secret beside it. The
  servers that a person [left alone](hosts.md#held-hosts-and-release), whose
  disks nobody freed, or that somebody else has are not free, whatever a
  `MeshiMachine` says: not by the provider ID of such a server either. To keep servers
  from clusters altogether, hold them, or use a meshi of their own.
- **Whoever may delete a `Machine` there may have its server erased.** That is the normal
  end of a machine, and it is not taken back: the [disks that the cluster
  took](#a-server-that-a-cluster-gives-back) are erased, unless the template says
  `disksOnReturn: Keep`. Scaling down, an update, deleting the cluster and a
  `MachineHealthCheck` delete `Machine`s too. Deleting a `MeshiMachine`, the
  `MeshiCluster` or a finalizer erases nothing, and neither does an object
  that has gone. Nor does deleting the namespace, although Kubernetes deletes every
  `Cluster` and `Machine` in it then: meshi goes by [what was deleted before
  it](cluster-api.md#when-a-machine-goes). And nor does deleting the CRDs of Cluster API, with which
  every `Cluster` goes: a person decides about each server then.
- **Only who may change meshi's installation changes the list.** The API and
  the UI show it nowhere and have no way to change it.
- **Never a namespace of the inventory.** The Secrets with the credentials of
  the ISP accounts are there, and whoever works with a cluster may often read
  the Secrets beside it. meshi does not start with such a list. Leave
  `meshi-system` out as well, for the same reason: meshi does not check that.
- **A machine tells something of the inventory.** Its conditions say how many
  hosts have the labels that it asks for, and what keeps them from being free. Once
  it has one, its status has the host's name, the server's ID at the ISP, its address and
  its location, and the conditions the operation's ID and step. Nothing else of a host
  is in there: no reason of a hold, no name of who has it, and not why an install or
  a give-back failed. A machine with `source: own`
  learns whether the inventory has a `MeshiOSProfile` of that name, and
  whether it is valid and for Talos; what is in it stays there, also where
  it is wrong.
- **Whoever may read the Secrets there is an administrator of the clusters.** Talos's
  providers keep the authorities of each cluster and the files of its administrator beside the
  `Machine`s: for the cluster `first` in `first-ca`, `first-talos`, `first-kubeconfig` and
  `first-talosconfig`. Whoever has a backup of the management cluster has them too.
- **The machine configuration** of a cluster holds its keys. meshi reads it
  from the Secret that the `Machine` names and checks it. For each install it stores it in
  the inventory's namespace, as [for a person's
  install](#the-machine-configuration-of-talos), until that has ended. Its
  words about it are keys and line numbers. The conditions of Talos's
  bootstrap provider, which can quote a value of the file, are not repeated.

**What Cluster API may do to meshi's objects.** Cluster API's own controllers
have the right to read, change and delete every object of the group
`infrastructure.cluster.x-k8s.io`, whatever the kind
([role](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/core/config/rbac/role.yaml)).
meshi's accounts, hosts and what is known of their disks are in this group
too. So as soon as Cluster API is installed beside meshi, whoever can act as
its ServiceAccount has [the rights on meshi's
objects](#what-rights-on-meshis-objects-mean) in every namespace, and with
them your servers. Cluster API itself touches only what its own objects name.
Treat its namespace, `capi-system`, as you treat `meshi-system`.

### Rights in meshi's namespace

With sign-in on, these rights in `meshi-system` equal full control of
meshi, and of every server it can reach. Kubernetes does not check what
meshi's API checks:

| A user who may | can |
|---|---|
| write `meshirolebindings` (the ClusterRole `meshi-auth-binding-editor`) | give anyone any role, themselves included |
| create `meshiusers` | make a provider user for a chosen subject, who gets the bindings that name that user |
| write the ConfigMap `meshi-auth` | change `auth.yaml`: providers, configuration bindings, the password policy |
| `get` `secrets` | read everything in the table above, and the client secrets |
| exec into meshi's pods, or change its Deployment | act as meshi |

The chart's ClusterRoles `meshi-auth-admin`, `meshi-auth-viewer` and
`meshi-auth-binding-editor` are for people who manage access with
kubectl ([Rights in meshi's namespace](authentication.md#rights-in-meshis-namespace)).
`meshi-auth-admin` reads only the Secrets `meshi-auth-keyring` and
`meshi-auth-bootstrap`. Prefer the API: it checks escalation and
records the person.

## Secrets

| Secret | Namespace | Holds | Read by |
|---|---|---|---|
| `meshi-api-tokens` | `meshi-system` | the `admin` and `viewer` API tokens, or their verifiers | meshi, from its mounted files |
| `meshi-auth-keyring` | `meshi-system` | the [keyring](#the-keyring), key `keys` | meshi |
| `meshi-auth-users-<uid>` | `meshi-system` | a local user's password hash and earlier hashes, TOTP seed and recovery code hashes (`password`, `history`, `totp`, `recovery`) | meshi |
| `meshi-auth-bootstrap` | `meshi-system` | the first administrator's temporary password (`username`, `password`, `expiresAt`, `uid`), until it is used or expires | meshi; the person who installs meshi |
| `meshi-auth-resets-<uid>` | `meshi-system` | a temporary password after a reset through Kubernetes, owned by the user | meshi; the person who reset |
| client secrets of identity providers | `meshi-system` | what `clientSecretRef` names | meshi, every 5 minutes |
| an account's credentials (`robot-main-credentials`) | the account's | `login`, `password` or `token`, optional `url` | meshi's sync worker and host controller, on every sync and operation |
| an account's SSH key (`robot-main-ssh`, type `kubernetes.io/ssh-auth`), one meshi generated or one you gave | the account's | `ssh-privatekey` | meshi's host controller, for each inspection and acquisition; meshi's account controller, at each reconcile, for the public half in `status.ssh` |
| an account's SSH password (`robot-main-ssh-password`, type `kubernetes.io/basic-auth`) | the account's | `password` | meshi's host controller, for each inspection and acquisition |
| the login of one server (`robot-main-2345678-login`) | the host's | `password` or `ssh-privatekey`, and `login`: which login it is for | meshi's host controller, for each login to that server; meshi's API, before it sets or removes the login |
| the machine configuration of one install (`robot-main-2345678-install`), until that has ended | the host's | `machineConfig`, and `operation`: which install it is for | meshi's host controller, before each step of that install until its installer is done; meshi's API, before it stores one |

- **Never returned.** The API answers with the name of an account's
  Secret, never its contents. Credentials, SSH keys and SSH passwords
  go into meshi (when you add or rotate them in the UI or the API),
  never out of it: for a password the API says only whether one is
  set, of a host's own login its kind, user, port and host key, and of a
  machine configuration, to who sends it for a check, the kind of
  machine, the cluster's name and address, and whether it has volumes.
  A key meshi generates has no download: only its public half and
  fingerprints are in the account's `status.ssh`, the API's answers and
  the UI. Temporary passwords are shown once.
- **Never logged.** At debug level meshi logs each call to an ISP's API
  with its method, URL and answer status, never its headers, so never
  the credentials they carry; it never logs Secret data, private keys,
  passwords, codes, tokens or cookies, nor a value of a machine
  configuration: what is wrong with one it says by the file's keys and
  lines.
- **Managed Secrets.** Secrets the API creates for accounts, a key
  meshi generates included, are labeled
  `meshi.zhurko.de/managed-by: meshi` and `meshi.zhurko.de/account`, and
  owned by their account; they are deleted with it. Removing an
  account's inspection, its key or its password through the API deletes
  only the `<name>-ssh` and `<name>-ssh-password` Secrets the API made,
  never the credentials Secret. A new key replaces the data of
  `<name>-ssh` only when the API made it; the account's annotation
  `meshi.zhurko.de/ssh-key` says whether meshi generated the key in it.
  The login Secret of a host has the label `meshi.zhurko.de/host` in the
  account label's place and is owned by its host. It goes with the login,
  and with the host. The same holds for the machine configuration of an
  install, which goes with the install. Secrets you create are never
  changed or deleted by meshi.
- **Least privilege at the ISP.** For Hetzner Cloud accounts that only
  need the inventory, use a token with Read permission: power
  operations, rescue boots (`acquire-rescue`), reverse DNS changes
  (`set-rdns`) and new SSH keys in the project through meshi are then
  impossible, whatever happens to meshi. A Robot web service user has
  the rights of the web service, resets, the rescue system and reverse
  DNS entries included. See [ISP accounts](accounts.md).
- **TOTP seeds** are stored as they are, since meshi needs them to check
  codes; passwords and recovery codes only as hashes. Encryption at rest
  for Secrets ([above](#what-meshis-serviceaccount-may-do)) protects the
  seeds in etcd.

### The machine configuration of Talos

An install of [Talos](profiles.md#talos) needs a file that holds the
secrets of a cluster. Whoever reads that of a control plane controls the
cluster. That of a worker holds what a machine needs to join it. This is
where the file is, from the request on:

| Where | Who can read it there |
|---|---|
| On the way to meshi | nobody, over [TLS](#tls). The API shows it to nobody again, and it is in no log, event, history or audit event |
| The Secret `<host>-install` | who can read Secrets in the host's namespace. Without Kubernetes it is in [meshi's database](#meshis-database), encrypted as every secret |
| On the way to the server | nobody: it goes over SSH |
| The memory of ump's rescue system | `root` there, until the installer is done |
| The partition `STATE` of Talos's disk | who has an administrator's certificate for that Talos, or the disk later: Talos does not encrypt it |

- **It waits as long as its install does.** meshi deletes the Secret when
  the install has ended or was withdrawn, and has no limit of time for it:
  an install on a paused account keeps its file until the account goes on
  or somebody cancels the install.
- **Copies of a store have it too.** A backup of the database that is made
  meanwhile holds the file, encrypted, for as long as you keep the
  backup. On Kubernetes it is in etcd as every Secret is, readable
  there without [encryption at rest](#what-meshis-serviceaccount-may-do),
  and a cluster whose audit policy records Secrets at the level
  `RequestResponse` writes it into its audit log.
- **An install that ends early may leave it in the rescue system.** ump
  removes the file there, also after a failure. Where it could not, the
  message of the install says so: restart the server, and it is gone. An
  installer that runs already goes on after a cancel or the deadline, and
  removes the file at its own end. meshi does not wait for that, and the
  message does not say it: until then `root` there can read the file.
- **The disk keeps it.** A release, an archive and a deletion erase nothing, and
  neither does a claim that somebody takes away by hand. Only a claimed host that is [given
  back](#a-server-that-a-cluster-gives-back) has the cluster's disks erased. Wipe the disk
  yourself in all other cases, such as from the ISP's rescue system, before
  the server goes back to the ISP or to somebody else.
- **The storage.** The installer comes from [ump's
  storage](profiles.md#the-storage) and reads the file as `root`. Who
  controls the storage could read it too, and so Talos is not installed
  from one over `http`, but for one at a private address.
- **Who answers in the server's place.** meshi gives the file only to a
  rescue system that has shown that it is the one meshi started. At
  Hetzner Robot the ISP names the host key of its rescue system. Hetzner
  Cloud names none, and meshi trusts the first one there: that is what an
  account's [`trustFirstHostKey`](accounts.md#a-rescue-systems-first-host-key)
  accepts, and with Talos it is a risk for the cluster's keys too. In the
  same way whoever may patch `meshihosts/status` [can send an
  install](#what-rights-on-meshis-objects-mean) that somebody asks for to
  another machine, and that machine gets the file.
- **The name is fixed.** No field and no parameter of a host names a
  Secret with a machine configuration. Else whoever may change a host, but
  not read Secrets, could have any Secret of the namespace sent to a
  server. The Secret says which install it is for, and an old one is never
  used for a new install.

When a file may have come into the wrong hands, make new secrets for the
cluster.

### Guards on meshi's own Secrets

The Secrets meshi writes for itself (the keyring, users' credentials,
the bootstrap and reset passwords) carry the label
`meshi.zhurko.de/system-secret: "true"` and the annotation
`meshi.zhurko.de/system-item`. So that nobody can point an account at
them, or plant one of them:

- An account whose `existingSecret` names a Secret with that label is
  refused by the API (`422`), and the controllers refuse it too (reason
  `SecretNotAllowed`), for credentials, the inspection key and the
  inspection password alike. A [host's own
  login](#a-login-of-the-servers-own) does not use one either.
- A Secret with one of their names but without both marks, made in
  advance by someone with rights in `meshi-system`, is neither read nor
  written; meshi logs an ERROR that names it.
- A provider's `clientSecretRef` may not name an account's Secret or one
  of meshi's own.
- While sign-in is on, the API refuses new accounts in `meshi-system`
  (`422`). The chart refuses `publicURL` while its `accounts` would go
  into the release's namespace.

## meshi's database

[Without Kubernetes](install.md#without-kubernetes) there is no RBAC, no
etcd and no Secret that Kubernetes guards. The rights on a few files of
one machine take their place:

| File | Who reads it | Who writes it |
|---|---|---|
| `meshi.db`, with `-wal` and `-shm` | learns the inventory, the OS profiles, the users and role bindings, and the names of the secrets, but not what is in them | **is an administrator of meshi**: can give a role to anybody, say how people sign in, and ask for any operation on any server |
| `meshi.db.key` | can open every secret in a copy of the database | can make the secrets unreadable |
| `tokens/admin`, `tokens/viewer`, where there are any | has the role, without a second factor | gives the role to whom they like |
| `auth.yaml` | learns the settings of sign-in, no secret | is an administrator of meshi |
| `meshi.db.sock`, while meshi runs | can run every [command](install.md#commands), and so is an administrator of meshi and reads its secrets | the same |

- **Modes.** meshi makes its files with mode `0600` and the directory
  `tokens` with `0700`, whatever the umask is. If other users have rights
  on the database or the key when it starts, it takes them away and logs a
  WARNING, for somebody may have used them. For a token file it only logs
  the WARNING, when it starts and whenever you write a new token: make
  the file private (`chmod 600`) and write another token into it. A file
  that belongs to another user, neither meshi's nor `root`, gets a WARNING
  too: its owner can read and change it whatever its mode is.
- **The directory counts too.** Who may write in it can put another file
  in the place of one of these, such as a token of their own, and is
  `admin` with it. At its start meshi logs a WARNING that names the
  directory of the database, of the key or of the tokens when other users
  may write in it, or own it. It does not look at the directories above,
  nor at that of `auth.yaml`. Keep the files in a directory of meshi's
  user alone, and run meshi as a user of its own, not as `root`.
- **The commands** give nobody more than these files do. meshi listens on
  a Unix socket beside the database for them, which is not on the network.
  It has the mode `0600` from its first moment, and meshi also asks the
  operating system who is on the other side, and answers only the user it
  runs as and `root` (on Linux and macOS). While meshi is stopped, `root`
  opens no database, and uses no token, that another user can put a file in
  the place of: that user could have `root` write to any file. So every
  directory on the way to the database and to the tokens has to be
  `root`'s, and nobody else may write in it. What the commands read from the
  database, the tokens and one-time passwords included, goes to the
  terminal or the pipe of who runs them, never to meshi's log: there is
  only a line with the command's name and the user. A secret that a
  command takes comes from the standard input, as everybody on a machine
  can see the arguments of a program.
- **What the key protects.** The secrets are encrypted with AES-256-GCM
  before they are written: ISP credentials, SSH keys and passwords, the
  machine configurations of installs, the keyring, password hashes, TOTP
  seeds, one-time passwords and client secrets. Each is bound to its
  place, so one secret cannot be put into the place of another. A backup, a copied file or a lost disk without
  the key gives none of them away. A deleted secret is overwritten, also
  in the write-ahead log.
- **An update leaves a copy** of the database beside it
  (`meshi.db.for-<version>-<time>`), for [going
  back](install.md#update-and-go-back). It has the mode `0600`, and the
  same key opens it. As in any backup, a secret that you delete or change
  afterwards stays in it: delete the copy when you do not need it any more.
- **What it does not protect.** Everything else in the database is
  readable: server names, addresses, prices, labels, OS profiles with
  their scripts, users and their emails, who asked for what. Who has the
  database and the key has the secrets, and so has who can become the
  user who runs meshi, or `root`. The key does not stop somebody from
  changing what is not encrypted. An encrypted disk helps against what
  the key does not cover.
- **Keep the key apart from the database** in your backups, and make one:
  without it the secrets are lost ([back up and
  restore](install.md#back-up-and-restore)).
- **A lost key** opens nothing for anybody, and meshi has no way around
  it. `meshi database forget-key` deletes what it had encrypted and keeps
  the rest ([how](install.md#when-the-key-is-lost)). It runs only when
  somebody asks for it, on a meshi that is stopped; meshi itself never
  does it. The credentials that are gone here still work at the ISP and on
  the servers. When you do not know where the key went, treat them as
  after a leak: make new ones, and delete the old ones there.
- **After a leak of the key**, `meshi database rotate-key` encrypts every
  secret with a new one ([how](install.md#give-the-database-a-new-key)).
  It does not help for a copy of the database that somebody has with the
  old key: change the ISP credentials, the SSH keys and the client secrets
  then, and make a new keyring.

### On a PostgreSQL server

With `--database postgres://…` ([with PostgreSQL](install.md#with-postgresql))
the database is in no file of meshi's, and other people come into play: those
who run the server, and whoever has the password of meshi's role.

| Who | Can |
|---|---|
| may write in meshi's tables: the role, the server's administrators, a role with `pg_write_all_data` | **is an administrator of meshi**: can give a role to anybody, say how people sign in, and ask for any operation on any server. meshi's audit log knows nothing of it |
| may only read them, or has a backup, a standby's disk or the archive of the server's log | learns the inventory, the users and their emails, and which secrets there are, but not what is in them |
| has the key file too | can open every secret, also those of old backups |

- **Give meshi a role and a database of its own.** The role needs no right but
  to own that database, and nobody else has to connect to it: who may, reads and
  changes nothing, and can keep a meshi from starting (`REVOKE CONNECT`, in [the
  guide](install.md#the-role-and-the-database)). `meshi database check` names what
  the role has beyond that, and which roles can write in the tables, by a right on
  a table or a column or as a member of another role. The server's superusers it
  does not name: they always can.
- **The password** is in a file with the mode `0600` for the user who runs
  meshi. meshi logs a WARNING when others can read it. It is in no log, no
  answer and no error of meshi's, and neither is the URL as you gave it, whatever
  is wrong with it, and wherever on the command line it stands: messages name the
  role, the server and the database only. But everybody on the machine sees the
  command line itself.
  What the server says of a failed statement goes into the log without its
  details, as these can repeat what is in a row.
- **The way there** is TLS, and meshi looks at the certificate and at the name in
  it. It never goes on without on its own, not even when the server says that it
  has none, as anybody between can say that too. With `sslmode=require` or
  `disable`, which somebody has to write, there is a WARNING at each start. The
  role's password never goes over such a way, nor what is left of it with MD5:
  only SCRAM, from which the other side learns nothing that it could sign in with.
  And with SCRAM the server has to show that it knows the password: one that lets
  meshi in without asking, as whoever has taken its address would, is refused.
  But who is between can still read and change everything else.
- **The key file** is on each machine that runs meshi, and never in the
  database. So who has the database has none of the credentials. No message, no
  log and no name of a session on the server has a key, only the ID of one: the
  first 8 digits of its SHA-256.
- **After a leak of the key** a [new key](install.md#a-new-key-with-postgresql) is
  not enough. A deleted or changed secret is not overwritten there as in a file:
  old rows, the server's write-ahead log, standbys, archives and backups keep it
  for long, encrypted with the old key. So whoever has that key and one of these
  has the old secrets. Only new ones help: make new credentials at the ISP and
  delete the old ones there, make new SSH keys, client secrets and passwords,
  replace the shared tokens, and end every session with `meshi keyring rotate`. Do
  it after the new key is in use.
- **A lost key** is one that no machine and no backup has any more. `meshi database
  forget-key` deletes what it had encrypted
  ([how](install.md#when-the-key-is-lost-with-postgresql)). It refuses while a meshi
  is connected, as that one has had the key when it started. A machine that is
  switched off it cannot see, but for the one whose meshi has led last: look there
  yourself. What is deleted stays in the places above, and the key opens it if it
  turns up.
- **The shared tokens** are in the database, encrypted, where there are any. A
  new one counts on every machine at once.
- **A machine that is cut off** from the database alone goes on with what it has
  read. Until the balancer sends nobody there any more, some seconds later, who
  was signed in there still sees it, also with a token or a session that was
  ended elsewhere meanwhile. Whoever can reach that machine past the balancer can
  do so for longer. Nothing can be changed there. No [terminal](#the-terminal) opens,
  and one that is open ends within about two minutes.
- **After a failover that lost changes, or a restore**, a right that was taken
  away can be there again, also that to a terminal, and so can a server's old login
  with its host key. The audit log is not in the database: it has the line
  `database.changes-lost`, and before that what was changed ([what to look
  at](install.md#what-is-there-again-after-a-loss)).

### The service

The deb and rpm packages run meshi as a service of systemd, with little to
gain for who finds a hole in it:

- **The user `meshi`**, whom the package makes, has no password and no
  shell, and no file but the database's. The package is not installed where
  somebody can sign in as a user of that name already: whoever did would
  have the database, its key and the shared tokens. `/var/lib/meshi` has the mode
  `0700`: no other user of the machine looks into it, and `root` is
  `root`.
- **`/etc/meshi/meshi.env`** belongs to `root` and has the mode `0640`:
  the service can read it, and not change it. Put no secret into it. It
  needs none: ISP credentials and client secrets go into the database, the
  key is in a file of its own, and so is the password for a PostgreSQL server.
  Who may write this file, or `auth.yaml`,
  is an administrator of meshi: the flags in it say how people sign in too.
- **The unit takes away what meshi does not need.** It has no capability
  and cannot get one. It sees the file system read-only except
  `/var/lib/meshi`, no home directories, no devices and no processes of
  others. Memory cannot be writable and executable, and of the system's
  calls only the usual ones for a service are left. `systemd-analyze
  security meshi` says 1.1, where 0 is the best and 10 the worst: what is
  left is the network, which meshi is for.
- **The settings are yours to change.** What you allow with `systemctl edit
  meshi` is allowed. A database in another directory needs
  `ReadWritePaths=` there.

The container of `compose.yaml` is confined in the same way: a user
without a name and a number of its own, 65532, a read-only root file
system, no capability, and no way to gain rights. Who may use Docker on
the machine is `root` there, and so an administrator of meshi.

### The first start without Kubernetes

A new database gets one person, `admin`, with every right, and a one-time
password. Nobody gets in without it, from the first moment that meshi
answers:

- **The password** has 20 random characters, works once and for 24 hours. It is
  in the database, encrypted, and nowhere else. The log says with which command
  to read it, and never what it is. That command answers the user who runs
  meshi and `root` ([the commands](#meshis-database)). Whoever signs in with it
  sets up an app and chooses another password before anything else.
- **No shared token is made.** `meshi token rotate admin` makes one when a
  script needs it, and records that as `auth.token.rotated`.
- **The database notes how people sign in**, together with its first tables. So
  a first start that is cut short, or a second one at the same time, leaves
  no database that lets anybody in another way. When meshi cannot make the
  person, it ends or waits; it never goes on without a sign-in.
- **Someone else cannot be first.** Between the start and your sign-in the
  sign-in page is open for the programs and people of that machine, and what
  they lack is the one-time password.
- **What weakens it is said.** `--sign-in=password` turns the second factor
  off, and the log has a WARNING at each start. It counts as a [setting below
  its floor](authentication.md#settings-below-their-floor) too. There is
  another WARNING at each start where meshi has taken the shared tokens
  because of an address in the network, also after it has left the network
  again. With `--sign-in=token` you have asked
  for them, and an installation from before has them until you [take it
  over](install.md#from-shared-tokens-to-people): there meshi says nothing.
- **The UI has no switch for it.** Who has taken over an administrator's
  session cannot turn the second factor off: that takes the flags or the
  `auth.yaml`, and so rights on the machine.

It does not protect meshi from the machine that it runs on. Who is `root`
there, or the user of meshi, can read the files, set up a password again and
add a token, second factor or not.

### Who reaches it

Without Kubernetes meshi listens on `127.0.0.1`, for every user and
program of the machine. They still need a token or a session, except with
`--auth-mode none`: then each of them is `admin`, and so is a web page in a
browser on that machine that gets past the [Host check](#the-host-check),
which is off until `--allowed-hosts` names the hosts. Use that mode only
[behind a proxy](#behind-an-authenticating-proxy).

## The `url` setting and outbound requests

Each account's Secret may hold `url`, the base URL of the ISP's API
(for a proxy of your own, or tests). meshi sends that account's
requests, with its credentials as HTTP basic authentication (Robot) or
a bearer token (Cloud), to that URL. Whoever can set `url` can therefore
make meshi send HTTP requests to any address its pod reaches: services
inside the cluster, the cloud provider's metadata endpoint, hosts on
your internal network. Error messages from the answers can show up in
the account's status (`lastSyncError`), where whoever can read the
account sees them.

`url` can be set by anyone who can write an account's Secret, and by
anyone who can create an account and a Secret in a namespace meshi
watches. It cannot be set through the API: `credentials` take only the
settings the provider type lists (`credentials.url: is not a setting of
provider type hetzner-cloud (settings: token)`, `422`), and the UI does
not offer it, so `accounts.write` does not decide where meshi sends
requests. A rotation through the API keeps a `url` the Secret holds.
meshi takes only an absolute `http` or `https` URL with a host. So:

- Give create and update rights on Secrets and `MeshiAccount` objects
  in watched namespaces to trusted people only.
- Restrict meshi's outbound traffic to what it needs: DNS, the
  Kubernetes API, HTTPS to the ISP APIs (`robot-ws.your-server.de`,
  `api.hetzner.cloud`), to ump's storage (`ump.zhurko.de`) and to your
  identity providers, and SSH to your servers' addresses on the
  inspection port and on the ports of servers with a [login of their
  own](#a-login-of-the-servers-own), and port 50000 of those that it installs
  [Talos](hosts.md#talos) on. A NetworkPolicy matches
  addresses, not host names; at the least, deny meshi the link-local
  range (169.254.0.0/16) and the cluster's and your internal networks'
  ranges other than the Kubernetes API (`networkPolicy.egress` in the
  chart).

meshi also reads the published OS profiles from ump's storage, over
HTTPS and without credentials
([OS profiles](profiles.md#the-storage)). Its address is a flag
(`--ump-storage`, `ump.storage` in the chart), never a setting of an
account or a profile, so no one sets it through the API. It must not
hold a user or a password: meshi does not start with a URL that has an
`@` anywhere, and the error does not repeat such a URL. meshi sends
nothing about your accounts or hosts there. What the storage answers, its
published profiles and its errors, is shown to everyone who holds
`inventory.read`.

## OS profiles

An OS profile decides who may log in to a server once it is installed,
and what runs in it as root before its first boot
([OS profiles](profiles.md)). meshi lists and checks profiles, and
installs one on a server when a person asks for it:

- **Who writes them.** Changing a profile of your own needs
  `accounts.write`, which `admin` holds and `operator` does not. With
  kubectl it needs the right to write `meshiosprofiles`, and meshi's
  roles do not count there.
- **The published ones are ump's.** Whoever can change the storage
  decides what they say. Use ump's storage or a mirror you control, and
  over HTTPS: over plain `http` anyone on the way can change them.
- **A profile cannot use up meshi's memory.** meshi reads the texts of
  everyone who may write a profile, and the storage's, within
  [limits](profiles.md#limits) on their size and form, and refuses the
  others before it works on them.
- **No secrets in a profile.** It is readable whole, scripts included,
  with `inventory.read`, by both shared tokens and with the read-only
  role above. It is an ordinary object, not a Secret: encryption at rest
  for Secrets does not cover it. A private key among a user's `keys` is
  refused, and neither the answer, the condition nor the log repeats it;
  meshi does not look for secrets elsewhere in the text. A second YAML
  document behind the profile, such as a machine's configuration with a
  cluster's keys, is refused, so that nothing lies there unread. The message
  repeats nothing of it.
- **Keys.** A profile names public keys only. meshi reads no file and
  asks no SSH agent for one, whatever the profile says
  ([keys of users](profiles.md#keys-of-users)).
- **`Valid` is no approval.** It says that ump understands the profile.
- **What an install puts on a server.** The profile's users, keys and
  scripts, and the public half of the account's SSH key for the
  administrator meshi logs in as afterwards. The private key stays in
  meshi, which signs its logins with it, and never goes to the server.

## SSH inspection

An inspection logs in to a host with the account's SSH key or password,
or with [a login of the server's own](#a-login-of-the-servers-own),
and runs read-only commands ([what it
runs](accounts.md#what-an-inspection-runs)). An acquisition does the
same with a few read-only commands more ([what it
runs](accounts.md#what-an-acquisition-runs)); what this section says of
inspections holds for it too. Both then look at [what is on the
disks](#what-is-on-the-disks).

**When meshi logs in by itself.** An inspection runs when someone asks
for it, or by itself with the account's `auto`. With the account's
[acquisition](accounts.md#acquisition) on, the default for accounts
added in the UI or through the API, meshi also logs in by itself to
every server that comes to the account later, whatever `auto` says. If
the account has a password and `passwordToNewHostKey` is on as well,
meshi then sends the password by itself to the first host key each of
these servers presents. An account written in git or with kubectl has
acquisition off until its `spec.acquisition` turns it on.

To the servers that are there when acquisition is turned on, meshi logs
in only when somebody asks for it: neither `auto` nor the acquisition
starts a login to one that nobody has looked at, and a login that failed
is not tried again by itself ([servers that were there
before](concepts.md#servers-that-were-there-before)). The mark for it is
in the host's status (`status.acquisition.arrival`), which whoever may
write the status of `meshihosts` in Kubernetes can change. A host that
kubectl or the API deletes comes back without it, as a server that is
new: with acquisition on, meshi then logs in to it by itself. It does so
too with the servers that only new credentials of the account list, for
example those of another project, however old they are: [add another
account](accounts.md#rotating-credentials) for them. In an account that has meshi take its
[new servers](#new-servers-that-meshi-restarts) it is stricter: there meshi logs in by
itself only to a server that it saw come, and to none of these. A cluster
whose CRDs are older than meshi does not take the mark; the account's
sync then fails with a message that says so, and meshi logs in to none of
its servers. An account that turned acquisition on under an earlier meshi
goes on as before: its hosts have no mark.

**What an acquisition proves.** It asks the running system, and takes
its word: which disks it has, how they are, how much memory. A
compromised or faked system can say what passes. The checks find broken
or missing hardware, not an intruder; do not take `Available` for a
sign that a server is clean.

**Host keys: trust on first use.** meshi has no list of the servers'
host keys. The first inspection of a host accepts the key the server
presents and records its SHA256 fingerprint in
`status.inspection.hostKey` (for an SSH host certificate, the
fingerprint of the certificate's key, so a renewed certificate is the
same server; meshi does not check the certificate's signer). Every
later inspection requires that key:
a server answering with another one is refused, never accepted, and
the inspection fails saying so. The weak moment is the first
connection; someone between meshi and the server at that moment would
be trusted. After the first inspection, compare the recorded
fingerprint with the server's keys (`ssh-keygen -lf
/etc/ssh/ssh_host_ed25519_key.pub` and the others, on the server through
a channel you trust). When a server is reinstalled, its key changes;
clear the recorded one only after you checked the new key
([how](accounts.md#host-keys)). An `install` by meshi records the new
system's key itself, the one its installer reported over the
connection that the rescue system's proved key protects; where the
installer reported none, it clears the recorded key, and the next
inspection trusts the first key it is shown. Who may patch `meshihosts/status` may
clear or set it (without Kubernetes, who may run meshi's commands may
clear it), and with the host's address, point the next
inspection at a server of their own, which receives the account's
password; keep that right with meshi's administrators.

**The rescue system's host key.** For an
[`acquire-rescue`](hosts.md#acquiring-through-the-rescue-system) meshi
logs in to the ISP's rescue system, as `root` on port 22, with the
account's key only. That system makes a new host key at each boot, so a
recorded one does not prove it. Hetzner Robot reports the fingerprints of the
host keys when the rescue system is armed, and meshi lets no other key
in. Hetzner Cloud reports none: there the operation is refused, before
anything is armed, unless the account has
[`acquisition.rescue.trustFirstHostKey`](accounts.md#a-rescue-systems-first-host-key)
on, or the older `passwordToNewHostKey`, which allows the same and more.
With it, meshi trusts the first host key the rescue system shows and
holds the rest of the operation to it. It does not trust a server that
also shows the recorded key, or one that the server showed before it was shut
down: that one started from its own disks, and
meshi runs nothing there. A server that started from its disks and has no
recorded key may let the account's key in as `root` as well. So the first
thing that meshi does in there is to ask what the system runs from, which
changes nothing. One that runs from a disk is not taken for the rescue
system: meshi does not keep its key, and neither resets it nor switches it
off ([hosts](hosts.md#where-the-server-starts-its-own-system)). Nor does
it do so to one that shows a host key nobody knows and refuses the
account's key, nor to one that refuses the connection. One that cannot tell
passes for the rescue system. Someone
between meshi and the server at that moment can then answer in the
server's place. They get no password and no private key, whichever of the
two settings it is, but they can make
up the hardware and the health of the disks that meshi records, and so
make a host `Available`. The key is in the operation's checkpoint only;
the recorded key of the server's own system stays as it is.

**A rescue system that meshi did not start.** An ISP may hand a server
over in its rescue system, and people boot them. An inspection or an
acquisition logs in there as in any system, and asks it what it runs from
([host keys](accounts.md#host-keys)). It records no host key of one that
runs from memory, because that key ends with the next restart. For a
server without a recorded key, trust on first use then holds for each
login, not for the first alone, until a system on the server's disks has
answered, or one that cannot tell what it runs from. Someone between meshi
and the server can answer at any of these logins. The account's key gives
them nothing. With `passwordToNewHostKey` they get the account's password.
The password of [a login of the server's
own](#a-login-of-the-servers-own) goes only to the host key that somebody
confirmed, here too. A server that has a recorded key is refused as soon as
it shows another one, and what it would say of itself does not count.

**The rescue system's password.** Hetzner Cloud answers the request that
arms its rescue system with a root password. meshi neither uses nor
keeps it: it is in no object, no event and no log.

**Passwords: the first connection.** For an account with a key only,
someone between meshi and the server at the first connection learns
nothing they can use elsewhere: the key never leaves meshi. With a
password, they can get the password. So meshi sends a password only to a
host key an inspection or an acquisition has recorded, and checks that
key before it offers anything; a server without a recorded key gets no
password. `trustFirstHostKey` changes nothing of that. The account's
`passwordToNewHostKey: true` lifts that rule and
trusts the first key a new server presents: someone between meshi and
the server at that moment then gets the password, and with it every
server of the account that has it. It is off by default; turn it on only
where you trust the network between meshi and the servers, and off again
once their keys are recorded
([setup](accounts.md#a-password-instead-of-a-key-or-as-well)).

A recorded host key is only as trustworthy as the first inspection
that recorded it, a login with a key included: a key login proves
nothing about the server, since a fake one can let any key in. For an
account with a key and a password, the key's first login is also the
password's trust point. Someone in the middle at that first connection
has their host key recorded, and gets the password at a later
inspection by refusing the key, with `passwordToNewHostKey` off. Before
you give an account that has a key a password too, compare the
recorded fingerprints with the servers' keys, as under trust on first
use above.

Who may change accounts (`accounts.write`, or `update` on
`meshiaccounts`) may turn `passwordToNewHostKey` on, as they may point
the account at another Secret. Who may patch `meshihosts/status` needs
no network position at all: they set a host's address and recorded
host key to a server of their own, request an inspection, and that
server receives the password.

**Passwords are weaker than keys.** A key in `authorized_keys` can be
held to meshi's addresses (`from=`) and to commands without forwarding
or a terminal (`restrict`); a password cannot. Whoever has it logs in
from anywhere with all the user may do, and can try it on every server
that answers. One password per account opens every server that has it. A
wrong one is tried again by the automatic inspection and acquisition
only after an hour, so meshi does not hammer a server with it. Prefer a
key; use a password where you cannot put a key on the servers yet, and,
for an account you only inspect, a dedicated user rather than root (an
[acquisition](accounts.md#what-an-acquisition-runs) checks the disks'
health only as root).

**Where the password lives.** In a Secret in the account's namespace,
under the key `password`: `<name>-ssh-password` when you set it through
the UI or the API (labeled as managed and owned by the account), or the
Secret `passwordRef` names. meshi's ServiceAccount reads it for each
inspection, through the Kubernetes API, without a cache; so can anyone
who may read Secrets in that namespace. meshi never returns it, never
logs it, and never puts it in events, conditions, the history, the
last operation or the audit log: an error says which ways meshi tried
(`the server refused the password`), not what it sent, and the audit
log records that a password was set, replaced or removed, and by whom.
Once [secrets in Vault](roadmap.md#then-secrets-in-vault) come, it can
live in Vault instead.

**A password sent back.** A server may send the password back, on its
error output, in its messages or in its answer. For an account with a
password, an error holds what the server said (its error output, why it
hung up or ended the command, login methods beyond the standard ones)
only from a connection in which meshi sent it the password, and none of
it when it holds the password (`what the server said holds the
password, so meshi does not show it`), in any letter case, and also where
line breaks or other control characters stand in place of its blanks. A
copy that the server cut or encoded is not found. From any other
connection, meshi leaves out all the server said, whatever it was.
Hiding only the words that hold the password would let someone between
meshi and a server, who cannot get the password past a recorded host
key, test guesses at it: they would send their guesses and read in the
host's status whether meshi hid them. An inspection whose answer holds
the password fails with a message that says so, and records none of
it, whatever the connection. meshi looks for the password in any
letter case, in the answer as the server sent it and in the facts as
they would be recorded, so that trimming a value, cutting it to its
length or writing it in lower case (a UUID, a MAC address) does not
let most of the password through. That check is still such a test, for
someone who controls what a server meshi logs in to prints (with the
key or the password) and who may read its host: they learn whether a
text they chose holds the password.

A server may also know a password that meshi does not send it in this
login. Where a host has a [login of its own](#a-login-of-the-servers-own),
that is the account's password: somebody may have set it on this server
too. In the look before an install that [keeps the
data](hosts.md#keeping-the-data), which uses the account's key only, it is
the account's and the one of the host's own login. meshi then shows
nothing the server said, and refuses an answer that holds one of them, as
above. Where it cannot read one of them, it does not log in: it could not
tell whether the answer holds it.

**What a server can do to meshi.** Little: an inspection asks for no
forwarding, no agent and no terminal ([a terminal](#the-terminal) is
another thing, and off by default; what a server can do to its page is
[there](#what-a-server-and-a-clipboard-can-do-to-the-page)), keeps at most 4 MiB of output
(and 4096 bytes of error output, reading and dropping the rest), only
parses it, and records at most 256 KiB of it. It ends when its time is
over, whatever the server does, also where the server breaks the SSH
protocol on purpose, and meshi goes on to the next host. It takes at
most 512 MiB from the server, and at most 3 MiB beside the output that
it reads: a server that sends more waits until the time is over, and
costs meshi up to 5 MiB of memory for that time. A server made for it
can have up to 3 MiB of that stay in meshi's memory after each
inspection, and up to 1 MiB after a login that it refuses, until meshi
restarts: the SSH library cannot let go of it. meshi tries such a
server again every hour where it inspects or acquires by itself, so
[hold it](hosts.md#held-hosts-and-release). Beyond that, a hostile
server can feed meshi wrong hardware facts, nothing more. Where its
words go into a
message (a condition, an operation, an acquisition's checks, the
history, the audit log), control characters and line breaks become
spaces: it cannot add a line to a list you print, nor send your terminal
an escape sequence. `status.hardware` keeps the facts as the server gave
them, so print those as JSON. It learns meshi's public key,
not the private one; but a password meshi sends it, it learns, and that
password opens the account's other servers that have it. If a server that was sent the
password is no longer trusted, change the password on the account's
other servers and in the account's password Secret, and do not inspect
that server with the account's password again.

What meshi asks around a rescue system and during an install goes through ump's
library. It ends in time in the same way, and has [bounds of its
own](https://github.com/ofzhur/ump/blob/v0.14.0/docs/library.md#the-ssh-transport): a
server made for it can have up to 5 MiB stay in meshi's memory for a connection, and up
to 512 KiB for each try while meshi waits for a system to answer.

**What the key can do.** One key logs in to every server of the
account, and so does one password. If it leaks, whoever has it logs in
as the inspection user on all of them. Hence:

- Prefer a **dedicated unprivileged user** to root. The inspection
  reads the hardware with what an ordinary user may read on common Linux
  systems; give the user no sudo rights, and
  restrict the key in `authorized_keys` with `restrict` and
  `from="<your cluster's egress addresses>"`
  ([setup](accounts.md#2-authorize-it-on-the-servers)). Such a user
  cannot read the DMI serial numbers and the system UUID, which are
  root's only: they stay empty, and the rest is read as usual. It does
  not see what is on the disks either, and the host says so. This
  advice is for accounts you only inspect. An acquisition is meant to
  log in as root: only root can ask the disks how they are, and for
  another user that check is left out.
- With **root** (the default `user`), the same restrictions in
  `authorized_keys` apply, and a leaked key is root on every server of
  the account. Use root where you cannot add a user, and for an
  account whose acquisition is on.
- A key with `restrict` gives nobody [a terminal](#the-terminal) either. Where
  you want one, write `restrict,pty`, and know that whoever has the key then has
  a shell with it.
- Use a key for meshi alone, not one of your people's, so that revoking
  it touches nothing else. A key meshi generates is one: one Ed25519
  key per account, made only when you turn SSH on for an account
  through the API or the UI without a key of your own (adding it, or
  setting SSH up later), or ask for a new key.
- A generated key is a Kubernetes Secret like any other: **anyone who
  may read Secrets in the account's namespace can read it**, and log in
  with it. Keep that right as narrow as for the credentials Secret.
  Keeping keys in Vault comes later
  ([roadmap](roadmap.md#then-secrets-in-vault)).
- A new key does not take the old one off the servers: meshi removes
  nothing from them. Remove the old public key from `authorized_keys`
  yourself, above all where it may have leaked
  ([a new key](accounts.md#a-new-key)).

What an inspection records (CPU, memory, disks with model, serial
number and World Wide Name, network interfaces with MAC addresses, the
machine's and the board's serial numbers and the system UUID from DMI)
is in the host's status, readable by everyone who can read the
inventory. An acquisition adds how each disk is and the MAC and IP
address of the server's BMC, which `viewer` sees as well. These are
inventory data, not secrets, but a serial number or a UUID can identify
the machine at its maker or its ISP, and a BMC's address says where its
management interface answers; keep the right to read the inventory to
those who may know them.

### A login of the server's own

A person with `hosts.update` can give one server a [login of its
own](hosts.md#a-server-with-a-login-of-its-own): a user, a port, and the
account's key, a password or a private key for this server.

- **It opens one server**, as long as the password or the key is used
  nowhere else. For a server whose password the ISP sent you, that is
  better than a password in the account, which opens every server that has
  it.
- **The account's password never goes to a user, a port or a host key that
  somebody set on a host.** So whoever may change hosts, but not accounts,
  cannot have it sent anywhere. The host key that a host's own login saw is
  recorded in a field of its own (`status.inspection.loginHostKey`), and
  the account's password does not go to that one either. That also holds
  after the login was removed, after an archive and a restore, and after
  going back to an older meshi.
- **A password goes only to a host key that somebody confirmed.** meshi
  shows the key that the server presents, and refuses the password without
  a confirmed one. It cannot tell whether that key is the right one:
  compare it with what the server's console says. A login with a key
  may do without: the key never leaves meshi.
- **Whoever may change the host cannot redirect it.** The password or the
  key is in the Secret `<host>-login`, whose name is fixed. The Secret
  names the user, the port and the host key it is for
  ([how](reference.md#host-login-secret)), and a login of the host sends
  it to no other. Somebody who may patch `meshihosts`, but not write
  Secrets, can remove a host's login, or break it by changing it.
  Somebody who may patch `meshihosts/status` can change the host's address
  and the recorded keys: a password still goes only to the confirmed key.
- **Nor can whoever may write accounts**, where meshi made the Secret. An
  account that names it as its own password, key or credentials is
  refused: by the API (`422`), and where kubectl wrote the account, by the
  controllers (`SecretNotAllowed`). meshi knows such a Secret by its label
  `meshi.zhurko.de/host`. One that you made with kubectl does not have the
  label unless you give it one, and then an account can use it, as it can
  [any Secret of the namespace](#what-rights-on-meshis-objects-mean) with
  a `password`.
- **Reading a host key** connects to the host's own IPv4 address, on the
  port asked for, and to nothing else. It sends no credentials and is not
  in the audit log. It tells whoever has `hosts.update` whether that port
  of that one server answers. Not more than 4 are read at once.
- **A server that is gone.** meshi reads no host key of a host that is
  `Missing`, and sets no login for it: its address may be another server's
  by now. meshi learns that from the account's sync, every 15 minutes by
  default. When somebody deletes a Cloud server, its address may be a
  stranger's before the next sync, and meshi would show the stranger's
  host key. That is another reason to compare it.
- **It is not used where the server is changed.** With it, meshi only
  reads, and opens [a terminal](#the-terminal) for a person who asks for one.
  The rescue system lets in the account's key, and an install that
  keeps the data shuts the server down with that key, never with the
  host's own password or key.
- **It goes when it is of no use any more**: once an install has taken the
  server's old system away, and when the host is archived. While an
  operation still cleans up on an archived host, it stays until that has
  ended.

### What is on the disks

After the hardware, and on the same connection, an inspection, an
acquisition and an `acquire-rescue` run a second script, which looks at
[what is on the server's disks](hosts.md#what-is-on-the-disks).

**What it reads.** As root, or through `sudo -n` where the login user is
not root and `sudo` asks for no password: the kernel's lists of block
devices and mounts, the signatures of partitions and volumes, how much
of the file systems is used, the system's `os-release`, host name,
`/etc/fstab` and `/etc/crypttab`, the sizes of a short list of folders,
and samples of disks and partitions without a signature, to see whether
they hold zeros ([all of it](accounts.md#what-an-inspection-runs)). With
an `inspect` with the parameter `folders`, it also measures the folders up
to two levels deep on each system's root (`du -x -d 2`) and sends the
names and sizes of the 64 largest.

**What it does not send.** No contents of files and no passwords. No
names of files, and of folders only those of the short list and, with
`folders`, the 64 largest on a system's root: home folders among them,
and so the names of users. Of `/etc/fstab` the script replaces mount options that it
does not know, such as a password or a credentials file, and what stands
before an `@` in a source, before anything leaves the server. meshi
keeps neither the sources of `/etc/fstab` nor the paths of key files in
`/etc/crypttab`. Of an answer that holds the account's password all the
same, or the one of the host's own login, in any letter case, meshi keeps
nothing, as with the hardware.

**What it writes.** Nothing on the disks. On a running system it starts,
activates, unlocks and mounts nothing. Only in the rescue system that an
`acquire-rescue` booted itself it starts arrays and activates volumes
read-only, mounts file systems read-only and without their journal, and
takes all of it back. An array or a volume that would write to the disks
all the same [stays
closed](hosts.md#looking-again-and-through-the-rescue-system). The script
refuses to start or mount anything where the system does not run from
memory. meshi never does it in a rescue system that somebody else booted.

**Limits.** meshi reads at most 1 MiB of the script's answer and takes
nothing of a longer one. It keeps at most 64 disks and 512 things on
them, in at most 256 KiB; of a server with more it keeps their number.
The look has 60 seconds on a running system and 3 minutes in the rescue
system.

**Who sees it.** Everyone who may read the inventory of the namespace:
the names of volumes, labels, mount points and systems are inventory
data, as the names of servers are. A label can say what a server is for;
give it no secret as a name. What the server said is in the host's
`status.disks` and its `MeshiHostDisks`. The decision about the disks
names what it loses in ump's words: volumes, systems, and the known data
folders on a system's root, such as `/srv`. So may the last check of a
look (`status.lastCheck`), the condition `DisksFree` and the history
entry `DisksChanged`, when a look finds such a folder new. The history
entry `DisksDecided` and the audit event `disks.decided` ([deciding about
the disks](#deciding-about-the-disks)) name volumes and systems, never a
folder. None of them names a folder that only an `inspect` with
`folders` measures. No log, other event, operation message or other
audit entry holds any of it, and the reason of a look that failed is in
meshi's own words.

The names of the 64 largest folders up to two levels deep on each
system's root are read only when a person with the right to install
asks for an `inspect` with the parameter `folders`. meshi keeps them in
the survey of the `MeshiHostDisks`, where whoever may `get`
`meshihostdisks` reads them; the API shows them only to people with that
right in the namespace, and leaves them out for others.

**A server can lie about its disks.** It tells what it wants to be seen,
and harms only itself: a server that hides its data looks empty, and
counts as free to be erased (`DisksFree` `True`, reason `Blank`). An
empty-looking server is no sign that it is clean. Names are cut, and
control characters and those that turn the direction of writing are
removed. The UI shows every name as text, apart from its own words.

### Deciding about the disks

What may happen to a server's disks is a person's decision
([hosts](hosts.md#what-happens-to-a-servers-disks)). A decision starts
nothing; an install that a person asks for writes only what it allows.
meshi writes a decision by itself in two cases. For such an install on a server
whose disks look empty: that decision allows blank disks only. And for a [new
server](#new-servers-that-meshi-restarts), where the account's rule says so: that one
allows what the last look found, which has to be a system and nothing else. It is void with
the first look that finds more, and as soon as the server is no new one any more; what the
object says does not matter then (`DisksFree`).

**Who may decide.** Saving a decision needs `hosts.install`, taking one
back `hosts.update`, and asking what a choice would do (the plan)
`inventory.read`: the plan stores nothing and reaches no server. A
release that frees the disks (`disks=free`) needs what a release needs,
`hosts.operate` and `hosts.install`. `operator` and `admin` have all of
them; `viewer` has `inventory.read` and may ask for plans, nothing more
([roles](authentication.md#roles-and-permissions)).

**What the API checks.** It makes the decision again from the stored
look, with ump, and takes it only when its hash is the one the person
saw and the `MeshiHostDisks` is the copy the plan was made from; a list
of what is lost that a client sends is refused as an unknown field. A
decision that frees the server for others where something known is
lost, and any decision without a look that frees the server or allows
whatever is on it, needs the host's object name typed (`confirm`). A
decision that leaves data on a disk it writes to, as [keeping the
data](hosts.md#keeping-the-data) does, frees no server: the API refuses
`free` for it, and `disks=free` of a release while there is one, which
the host controller refuses too. The host is `Pending` until that
decision is taken back, so that no cluster claims it. A decision is
refused on a claimed or archived host, on a server somebody left alone,
and while an operation other than an install is under way. Once an
install took the decision (`usedBy`), the API neither changes it nor
takes it back until the install ended. A plan takes at most 5 seconds, and a replica
makes at most 4 at a time; a wish has at most 32 KiB, a decision 64 KiB,
a note 256 bytes.

**Kubernetes is another way in.** The typed name and the rule for `free`
are the API's, not the object's. Whoever may `create`, `patch` or
`update` `meshihostdisks` may write `spec.decision` directly and allow
the loss of anything,
`free` included, without a trace in meshi's audit log
([what rights on meshi's objects mean](#what-rights-on-meshis-objects-mean)).
The CRD checks only the form: hashes, lengths, the source. An install
asked for by annotation, or a decision written with a patch, skips the
typed name and `hosts.install`, but **not** the check before the first
write: in ump's rescue system meshi compares the disks with the decision
once more, and any difference stops the install with nothing written.
Who may patch `meshihostdisks` can allow the loss all the same. One
exception to that check: what `status.written` names, while the
decision is marked as used by an install that ended, counts as that
install's half-written leftovers and is not compared; who may patch
`meshihostdisks/status` can write it.

**"Looks empty" is no proof.** An install needs no decision for a
server whose disks look empty. Where meshi recognises nothing, it reads
samples and finds zeros there; data without a signature that lies
between the samples is not seen. Where that may be so, decide about the
server before you install.

**What is recorded.** `disks.decided`: the way, the source, `free`, the
hash, how many things are lost and how much they hold, and up to 20 of
their names, then `and 14 more`; never a folder's name and never the
note. `disks.decision-removed`: one taken back. A release records them
too, by the host controller with the operation and who asked for it:
`disks.decided` with the source `Release` for `disks=free`, and
`disks.decision-removed` for `disks=ask` where there was a decision.
The event of an install's end (`operation.succeeded`, `operation.failed`
or `operation.cancelled`) has the hash and the way of the decision it
used, and how many things it lost and how much they held. The host's
history has `DisksDecided`, `DisksChanged`, `DisksRunOut`,
`DisksDecisionRemoved` and `Installed`. The note is in the decision, which whoever may
read the inventory reads: write no secret there.

### A server that a cluster gives back

A cluster's servers hold its secrets: the [machine
configuration](#the-machine-configuration-of-talos), its keys, and what its
programs stored. So a claimed host is to be [given
back](hosts.md#giving-a-claimed-host-back), and meshi erases what the cluster left on
its disks before the claim ends.

**What it takes.** This is the one thing that meshi erases without a decision about the
disks. It takes three things together, and the lack of one is never a reason to erase:

- The order, `spec.giveBack` with `disks: Erase`, on a host that is claimed. meshi writes
  it for a machine of a cluster, while Cluster API deletes its `Machine` and waits for
  nothing but the server ([when a machine goes](cluster-api.md#when-a-machine-goes)). The
  API writes no such order; whoever may patch `meshihosts` in Kubernetes does.
- meshi's record of the disks that installs of this machine took (`status.claimed`),
  written before their first write. Without it nothing is erased, whatever the order
  says: the server is switched off.
- Disks that still hold what the cluster left there, looked at in the rescue system right
  before the first write ([what is erased](hosts.md#what-is-erased)). A server on
  which somebody installed or restored another system since is not touched.

A claim, a machine, a cluster, a host or an account that has disappeared erases nothing. The
API refuses the action from everybody. What the host controller cannot see
through is a forged record: whoever may write `meshihostdisks/status` and `meshihosts`
can have any server of the namespace erased ([what rights on meshi's objects
mean](#what-rights-on-meshis-objects-mean)).

**What erased means.** The partition tables and the small partitions, where Talos has its
keys, are overwritten first, so that nothing starts from the disks any more. Then
each disk is told to discard everything, and that counts only when it is read back; else
the whole disk is overwritten with zeros and read back. meshi says `erased, and read
back empty`, and that is all it knows. A drive may keep copies in blocks that it
has replaced or put aside, which only its own secure erase reaches. Where that is not
enough, destroy the cluster's secrets as well, by making new ones, and have the ISP
replace the disks.

**What is not erased** is named: a disk that was missing, one that failed, and
everything where a person gave up. The host is `Held` then, and its note says so: `not
erased: may hold the secrets of clusters/first-abc`.

**Until it is done** the host stays claimed, so that nobody else gets the server. A host
that is deleted meanwhile, with its account or alone, stays for that as well.

What the cluster knows does not end with that. Its secrets may be on its other
servers, in the management cluster and in backups.

## The terminal

meshi can open a shell on a server for a person. Whoever has it has what the
user on the server has, and that is root by default. So **it is off until you
turn it on** ([how](install.md#terminals-on-hosts)), and it takes much to get
one. While `terminal.enabled` is false the path answers `404`, as one that does
not exist, nothing logs in anywhere for it, and nothing else on this page is
different.

A person opens one on [a page of the UI](ui.md#a-terminal-on-the-server). What
follows holds for that page and for [the path in the API](api.md#a-terminal-on-a-host)
behind it.

### What it takes

A terminal opens only when all of this is true. meshi looks at the session, the
user, the role bindings and the host right before it logs in, and past its cache:

- **The setting** is on, and `publicURL` is set.
- **A signed-in person.** A shared token opens none, also not one that was typed
  into the sign-in page, and in auth mode `none` nobody does.
- **`hosts.shell` in the host's namespace**, which only the role `admin` has.
  On [meshi's own server](#meshis-own-server), in all namespaces.
- **A second factor** that was given to this very session at most
  `sessions.codeValidFor` ago ([the ticket](#a-second-factor-again)). It goes with
  the first message, never in an address or a cookie. Who has none that meshi can
  check opens no terminal: a local user without an app, people of GitHub and
  Google, of a provider without `maxAuthAge` or with one longer than
  `codeValidFor`.
- **meshi's own page.** The `Origin` of the request has to be that of `publicURL`
  to the letter. Browsers ask nobody before they open a WebSocket to another
  site, and send that site's cookies.
- **A host key that meshi knows**, from an inspection, an install, the rescue
  system that the server waits in, or a person. There is no trust on first use
  here, and `passwordToNewHostKey` means nothing here.
- **That somebody looked at it.** Before the first terminal the person confirms
  that this host key is the server's. When the login went through, meshi notes on
  the host the user, the port and the key that they saw (the annotation
  [`meshi.zhurko.de/terminal-login`](reference.md#meshizhurkodeterminal-login)),
  and asks nobody again until one of the three changes. So an operator who sets
  another login for a server cannot send an administrator there unseen.
- **The login that the person saw.** The request names it. If the host has
  another one by then, nothing logs in.
- **The host's name, typed**, where a cluster claimed the host.
- **Nothing under way there**: no operation of several steps, and no install that
  did not finish. An operation that begins later never waits for a terminal: the
  terminal ends.

### Where it logs in

Where an inspection does, and with the same: the host's own login, the
administrator of the system that meshi installed, or the account's SSH settings.
A server that waits in the ISP's rescue system is entered there, as root with the
account's key. The key never leaves meshi, which signs the login with it, and a
password goes to the known host key only. meshi asks the server for a terminal
and a shell and for nothing else: no agent, no forwarding, no environment, no
files. A server can open nothing back.

A server that takes no SSH has no terminal, and the message says so. For Talos
`talosctl` is the way.

### When it ends

| What | How soon |
|---|---|
| The shell ends, or the page closes | at once |
| No key for `terminal.idleTimeout`, by default as long as a session may be idle | at that time. What the server shows does not count: a server cannot keep a session open |
| `terminal.maxDuration` (an hour) is over, and the person proved no second factor again | at that time |
| The session ends, or the user is disabled or deleted | about 5 seconds |
| `hosts.shell` is gone: a binding was removed, or changed | about 5 seconds, also when that was done through another replica |
| meshi cannot look whether all this still holds: its database is away, or the Kubernetes API | 1 to 2 minutes. A balancer that asks `/readyz` cuts it [within seconds](install.md#terminals-on-hosts), unless it was opened before the balancer's last reload |
| `terminal.enabled` was set to false in `auth.yaml` | about 15 seconds. In a ConfigMap of your own, that long after the kubelet has brought the file, a minute or two |
| `api.auth.terminal.enabled` was set to false in the chart's values | when the upgrade replaces the pod that it is on, a minute or so. The message is that of a meshi that stops, and the next terminal does not open |
| An operation of several steps begins on the server; the host is archived or deleted, or gets another address or login; meshi was told to forget its host key | about 5 seconds |
| The server or the page gives no sign of life | 75 to 100 seconds |
| meshi stops, or [has lost the lead](install.md#when-another-server-takes-over) of several on PostgreSQL | at once, also when it is updated |

**In an incident, end the person's sessions** (**Administration → Users**, **Sign
out everywhere**, or disable the user): that is the fastest way, for the terminals
too. What runs in the shell gets the hang-up of a lost SSH connection. For long
work, use `tmux` on the server.

A person may have 10 terminals open per session and replica.

### What a server and a clipboard can do to the page

What a server sends is drawn by a library, xterm.js, inside meshi's own page. The
page keeps both apart:

- **A server draws characters, and nothing else.** It sets no title of the tab and
  of the page, moves and measures no window, makes no link, and reads and writes no
  clipboard (OSC 0, 1, 2, 8 and 52, and the orders for windows). It gets the usual
  answers of a terminal: what kind it is, and where the cursor stands. It could
  draw something that looks like a question of meshi's. **meshi asks for no code
  and no password inside the terminal**: all its fields are outside the black
  area, and so are the name of the server, the user and the address.
- **A server does not hold the browser up.** An order for more lines, columns or colors
  than the terminal has is left out, a letter gets 30 marks at most, a fifth of each
  second at most goes into how wide letters are that the browser has never drawn, and
  the page draws in small pieces: **End** works in between. What remains is the drawing
  itself. A large window that a server fills with other letters and colors again and
  again takes a second or two each time, and so does **End** then.
- **A paste loses its control characters**, all but tab and the ends of lines,
  whether it comes from the keys, the menu, the middle button of the mouse or by
  dropping a text there. So a web page cannot hide a mark in a text that ends the
  paste and has the rest run. Where the shell does not say that it can tell a
  paste from typing (`bracketed paste`), it would run each line at its end: the
  page shows such a text first, with what cannot be seen in it, and asks.
- **What you type and what the server shows go nowhere else**: not into a log, an
  address or the browser's storage. The proof of the second factor stays in the
  page's memory.

What remains is a defect in the library itself: a server could then run code in
meshi's page, with the session of an administrator. There has been one, in 2019.
meshi has a fixed version of it, its page loads and runs only what comes from
meshi, and only whoever opens a terminal loads the library.

### meshi's own server

Whoever is root on the machine that meshi runs on can read its keys, its database
and its tokens, and so take any role. So a terminal there takes `hosts.shell` in
**all** namespaces. meshi knows that machine by its network interfaces, and by
`--node-addresses`, which the chart gives the node of the pod. **It cannot always
tell**: behind NAT (a public address that no interface has), in a container
without that flag (Docker), on a node that has another address there than at the
ISP, and for other machines whose root can take any role as well. Those are the other
nodes of the cluster, which can reach meshi's Secrets. With a [PostgreSQL
server](#on-a-postgresql-server) they are the machines of the other meshis, which have
the key and the password, and the server itself. And they are the proxy or balancer in
front of meshi, which sees every password. Name them in `--node-addresses`, for each
meshi, or put those hosts into a namespace of their own, where only people who are
`admin` everywhere have a role. Where it cannot read its interfaces, meshi takes
every server for its own.

### What stands against whom

| Threat | What stands against it | What remains |
|---|---|---|
| A stolen session, such as a copied cookie | No terminal without the ticket, which the page has and the cookie has not; and no second administrator either ([a second factor again](#a-second-factor-again)) | A cookie that is copied **and used** in the first 60 seconds after a sign-in at a provider. Code that runs in meshi's own page |
| A stolen password | The app | Where `local.mfa.required` is off, a password is enough to set up an app for whoever has none, and so for a shell. Leave it on, or terminals off |
| The stolen session of an administrator, in another way | A shell would be the quiet way, and it is closed without the ticket | As before, such a session can install a server with a profile of its own. That restarts the server, and it is in the host's history |
| A computer that somebody left open | 15 minutes: the code, the session and the terminal | These 15 minutes, or what you set instead |
| Another site opens the WebSocket | The exact `Origin`, the `SameSite=Strict` cookie, the ticket | |
| Another site sends a browser to the terminal's page while somebody types | The page opens a shell by itself only right after the button on the host's page was pressed, and once. Else it waits for a click on **Open** | |
| Somebody between meshi and the server, or somebody who changed the host's login | The key must be known, and an administrator looked at this very login | Whoever confirms without comparing; whoever may write the [host's status and annotations with kubectl](#what-rights-on-meshis-objects-mean) |
| A server that floods, hangs or never stops | meshi reads no more than 512 KiB ahead of the page, and takes no more than 3 MiB from the server ahead of that, in whatever pieces it comes: about 5 MiB of memory. A login gets 1 MiB and 20 seconds; signs of life go every 25 seconds. A terminal ends in time whatever the server does | A server that was changed to cost memory takes up to 40 MiB per terminal while it is open. After 1 GiB of output (64 GiB with AES) it can keep what it holds then, and the TCP connection, until meshi restarts; the log names it. A server made for it can also have about 5 MiB stay after each terminal, which the log does not name, and up to 1 MiB after a login that it refuses |
| A server that wants into meshi's log or messages | No message about a terminal holds a word of the server's. In the page [it only draws characters](#what-a-server-and-a-clipboard-can-do-to-the-page) | A defect in the library that draws them |
| A web page puts a command into the clipboard | [What is taken out of a paste, and what is asked about](#what-a-server-and-a-clipboard-can-do-to-the-page) | Whoever pastes one line without reading it, and then presses Enter |
| A right that is taken away | The terminal ends within seconds | What the person left on the server: a key, a user, a program. A shell is also a way to learn a password that meshi sends to that server. After a database on a PostgreSQL server has lost changes, or a backup was put back, [the right can be there again](install.md#what-is-there-again-after-a-loss) |

**With several replicas**, on Kubernetes or with a PostgreSQL server, a terminal
belongs to the one that answered; any of them opens one, whichever leads. The limit
of 10 counts for each. On PostgreSQL each has its own `auth.yaml`, and terminals have
to be [on in all of them, or in none](install.md#terminals-on-hosts): where they are
off, a change of who may sign in goes through without a second factor from whoever
cannot be asked for one.

## Operations: blast radius and safety rails

`power-off`, `power-off-hard`, `reboot`, `reset`, `acquire-rescue`,
which has the server shut down and restarts it twice, or once and leaves it in
the rescue system, and `install`, which resets it twice, or restarts it once
where it waits there, and writes a new system, are an outage of a production
server.
Bulk actions in the UI can switch or reboot many hosts at once, and [move many
servers to the rescue system](hosts.md#many-servers-at-once); they do
not offer `power-off-hard`, `reset` and `install`.
meshi's safety rails:

- **Nothing destructive by itself.** A sync never switches power and
  changes no server. The one thing it adds at the ISP is the public half
  of the account's key, for an account with `registerKey` ([what stays
  at the ISP](#what-meshi-leaves-at-the-isp)); servers that vanish from
  a listing become `Missing`, they are not deleted; inspections and the
  acquisitions meshi asks for only read, also when they look at [what is
  on the disks](#what-is-on-the-disks). To a server that was there
  before the account's acquisition was turned on meshi does not even log
  in before somebody asked for it. meshi boots no server into a rescue
  system, and installs no system, unless somebody asked for that
  operation on that host. There are two exceptions, both for the rescue system only and
  in an account that wants its servers there. A server that somebody had
  moved there meshi [moves back](#a-server-that-meshi-moves-back) after a restart. And
  where somebody turned that on for the account, it moves a [new
  server](#new-servers-that-meshi-restarts) there that nobody has used. It erases disks
  only on an order for that host, as an install or as a [claimed host that is given
  back](#a-server-that-a-cluster-gives-back).
- **Claimed hosts need `force`.** A power operation on a host that a
  cluster machine holds is refused unless the request says `force`: the
  API answers `409`, and a request by annotation fails without
  touching the server. `force` needs the permission `hosts.force`,
  which only `admin` holds, and cancelling any operation on such a host
  needs it too. An `acquire-rescue`, an `install`, a `hold` and a `release` are
  refused on a claimed host, with `force` or without, and so is a
  decision about its disks: its machine runs there ([claimed
  hosts](hosts.md#claimed-hosts)). Once the host is to be given back, what would start
  its old system is refused with `force` too, and nobody cancels the give-back. Whoever may
  patch `meshihosts` in
  Kubernetes can clear `spec.consumerRef`, and whoever may write
  `meshihostdisks` can decide there all the same.
- **Only its machine has a claimed host installed.** The host controller lets
  an install through on a claimed host whose requester is
  `machine:<namespace>/<name>`, as `spec.consumerRef` has it at that moment, and
  no other ([installing a claimed host](hosts.md#installing-a-claimed-host)).
  The API gives nobody such a name: those of people, tokens and proxies begin
  with `user:`, `token:` and `proxy:`, whatever comes after that, and no request
  can say who asks. In Kubernetes the name is no proof: whoever may patch
  `meshihosts` can write both the claim and the request. While such an install is
  asked for or runs, and where it left the host held, the API sets no login for the
  server, so that no person confirms a host key in between.
- **A server left alone stays alone.** Somebody who knows that a server
  is in use says so, and its host is `Held`: nothing is installed on it,
  and no cluster claims it, until somebody releases it. meshi never holds
  or releases a host by itself. Holding needs `hosts.update`, releasing
  `hosts.install`, both with `hosts.operate`: the careful direction needs
  less. The API server refuses a claim and an archive of a held host
  whoever asks, and the API refuses to delete it, or its account.
  `spec.hold` says who, since when and why, and so do the host's history
  and the audit log. Two things bypass it: whoever may patch
  `meshihosts` in Kubernetes can remove `spec.hold`, and a held host that
  kubectl deletes comes back without its hold
  ([held hosts](hosts.md#held-hosts-and-release)). Power actions stay
  allowed, and the UI's dialogs say first who left the server alone. An
  install holds its host too, with the reason `Install`, from its first
  step until somebody releases it; on a claimed host until the install went
  through.
- **Half-written disks start nothing.** Once an install's installer may
  have written, nothing meshi does starts the server from its disks: the
  install's cleanup leaves it in ump's rescue system, an install again
  that ends before its own installer writes leaves it there too, and an
  `acquire-rescue`, which ends by starting the server from its disks, is
  refused while the host is held for such an install. A person who
  restarts the server, or releases the host, decides otherwise.
- **A system that does not shut down is not cut off.** An `acquire-rescue`
  presses the ISP's power button for the server, once, and goes on only when
  the ISP says that the server is off: a server that answers no more may still
  write. One that is on after 15 minutes runs on, and the operation fails; one
  whose power the ISP does not tell is refused before anything is armed. Two
  things allow the reset, and both are a person's: `hard` in the request, for
  that operation, and a decision about the disks that lets everything on them
  go ([hosts](hosts.md#when-the-server-does-not-shut-down)). A server that
  answers nothing, and whose disks were empty at the last look, counts as one
  with nothing to shut down, unless meshi began an install there since: it is
  reset at once. If somebody installed a system there by hand since, shut that
  down first. Where nobody allowed it, meshi cuts the power only of a server
  that shows the rescue system right before that. The audit log has `hard`, and
  with `clean` how it went, where meshi knows that. The press needs no login.
  Before it meshi reads the server's host keys; where it knows none of them it
  tries the account's key once, and asks only what the system runs from. A
  server that meshi had shut down it starts again: when the ISP refuses, it
  asks for up to 6 hours, and for 30 minutes at least once it is back after a
  stop. Three kinds may stay off
  ([hosts](hosts.md#when-the-server-does-not-shut-down)), and the message says
  so.
- **Confirmation in the UI.** The UI asks before it switches a server
  off or reboots it, and for `power-off-hard`, `reset`,
  `acquire-rescue` and `install` you type the host's object name, which
  is unique, not the server's name it shows as the title, which may
  repeat. For `acquire-rescue` and `install` the API checks the name
  too (`confirm`; `422` without it); for the others only the UI asks.
  Where many servers are moved to the rescue system at once, you type how many
  they are, below a list of them with what is on their disks; when that list
  changes, you type it again. Each request has its own host's name then, and a
  decision about the disks is saved for the look that the list shows, or
  refused. Nothing there replaces a decision to keep the data, or allows the reset
  of such a server; one of which that decision does not hold any more is left
  out.
  It asks before every bulk power action, and before it sends `force`
  for a claimed host. The dialogs that switch off or reboot open with
  the focus on **Cancel**, so a stray Enter closes them instead of
  confirming.
- **SSH keys only on request.** meshi makes a new key for an account
  only when someone asks, and the UI asks first: servers that hold the
  old public key no longer let meshi in by key, and meshi removes
  nothing from them. The edit dialog says the same before a save that
  deletes or replaces a key meshi made.
- **Into the rescue system and back.** `acquire-rescue` writes nothing
  on the server's disks: what it starts and mounts there to see what is
  on them is read-only. It disarms the rescue system when it is done,
  when it fails and when it is cancelled, and starts the server from its
  disks again, or switches it off when it was off. With `then=wait` it
  [leaves the server there](#servers-that-wait-in-the-rescue-system), and
  no cleanup starts from its disks a server that waited there. Where the
  server started its own system in place of the rescue system, it asks that
  system at most what it runs from, and neither resets it nor shuts it
  down. It does the same with a system that shows an unknown host key and
  does not let meshi in, or refuses its connections, and says so. A
  server that answers nothing at all for 5 minutes may run its own system behind a
  firewall, also where the rescue system had let meshi in before: it is asked to
  shut down once more, and started when it is off, but [reset only where that cuts
  nothing off](hosts.md#a-server-that-answers-nothing). A rescue
  system somebody else armed it leaves alone, and fails. What it leaves
  behind at the ISP is the [account's public
  key](#what-meshi-leaves-at-the-isp).
- **Writing only what was decided.** An `install` writes to the disks
  that the decision about them names, and on a server without a
  decision only to blank ones. It compares the disks with the decision
  before it restarts the server and once more in ump's rescue system
  right before the first write; any difference ends it with nothing
  written, and the server starts its old system again. From the moment
  it marks the decision as used, the API takes it back no more. Once the
  installer may have begun to write, a failure or a cancel leaves the
  server in ump's rescue system and the host held: meshi never starts a
  server from disks it may have written half
  ([installing an operating system](hosts.md#installing-an-operating-system)).
  Where the decision [keeps the data](hosts.md#keeping-the-data), the
  installer first says what it would write (`install.sh --plan`, which
  writes nothing), and that is compared with the decision as well.
  An `install` loads ump's rescue image of `--ump-rescue-version` only,
  and a rescue system that does not prove its host key, or whose
  installer cannot run detached, is refused before anything is written.
- **Shut down, not reset, where data stays.** An `install` that keeps the
  data logs in to the running system with the account's key, as `root` or
  through `sudo -n`, and shuts it down (`systemctl halt`) before the
  provider resets the server. It does so only on a system that shows a
  host key meshi has recorded for the server, or the key of a system that
  an earlier install started there, so that another machine at the same
  address does not take the shutdown in its place; a server of which meshi
  knows no key is refused. A system that is not down after 5 minutes, or
  that lets nobody in, is not reset: the install ends with nothing
  written. It counts as down once nothing has answered for 2 minutes; a
  service that takes longer to stop [may still be cut
  off](hosts.md#how-it-runs). Nor is a server reset, after a cancel
  during the shutdown, that shows a host key which neither meshi knows
  nor the ISP reported for its rescue system, also with the account's
  `passwordToNewHostKey` on. After a cancel later on, meshi may log in as
  `root`, with the account's key and never a password, to a system on
  port 22 whose host key it does not know: a rescue system was given that
  key and lets it in. It only asks there what the system runs from, which
  changes nothing. A system that does not let it in, or that runs from a
  disk, is not reset. On a server that waits in the rescue system such an install
  starts only where its old system shut down before it was moved there, and where
  nothing uses the disks for writing as the server leaves that system: a volume
  that somebody mounted there, a rebuild or a repair ends the install before
  anything happens. A server that was off before the install has its
  power cut only while it shows that it is in the rescue system; else it
  is asked to shut down, but not where its own system started in place of
  the rescue system: that one stays on.
- **No second reboot.** An operation that meshi was running when it
  stopped runs again under the next leader only if its action is on a
  list of those that do no harm the second time: `refresh`, `inspect`,
  `acquire`, `accept`, `power-on`, `power-off`, `power-off-hard`,
  `set-rdns`, `hold` and `release`. A `reboot` or `reset`, and any
  action added later that is not put on the list, is not sent again; it
  ends `Failed` (`interrupted: ...`) for you to check the server. An
  operation of several steps records each step before it starts it and
  resumes at that step. It repeats a step that may have reached the ISP
  only if the step is safe to repeat, or checks first whether it went
  through; a step that can do neither ends the operation as interrupted,
  and its cleanup runs. An install never starts its installer a second
  time: it follows the one that runs.
- **Roles.** `viewer` cannot request anything; `operator` can switch
  servers, decide about their disks and install them, which erases what
  a decision allows, but not delete hosts, force claimed ones or change
  accounts. Bind `operator` and `admin` per namespace, only to people
  who may erase those servers.
- **Each action's own permission.** Every action needs `hosts.operate`;
  an action that changes a setting at the ISP, or what meshi says of the
  host, needs what changing the host needs too: `set-rdns`, `accept`,
  `acquire-rescue` and `hold` need `hosts.update`, and `install` and
  `release` need `hosts.install`. Cancelling an operation needs `hosts.operate` and the
  action's own permission, not `hosts.force`, also for a request that
  had `force`; on a claimed host it needs `hosts.force` too. A table in
  the API types names each action's permission,
  capabilities, parameters and steps, whether it asks for the host's
  name, and whether it runs on a claimed host and on a server that
  somebody left alone; both the API and the host controller check
  requests against it.
- **Parameters, not secrets.** An operation's `params` are plain,
  bounded strings (at most 16, names of letters and digits, values of
  at most 256 bytes without control characters); an action refuses
  any it does not take. They show in the audit log, the host's
  annotation and meshi's log, so no action takes a secret as a
  parameter. The [machine configuration](#the-machine-configuration-of-talos)
  of an install of Talos is a field of the request of its own, which goes
  into a Secret and nowhere else.
- **Accepting a host leaves a trace.** A host that meshi ruled out, or
  could not look at, is `Available` only once an acquisition finds it in
  order, somebody accepts it with a note that says why, or the account's
  acquisition is turned off. Who accepted it and the note are in the
  host's record and history and in the audit log.
- **Paused accounts** start no operations but `hold` and `release`,
  which change only the host; one already under way ends or cleans up.
  **Archived hosts** start none; one of several steps under way when its
  host was archived only cleans up.
- **A record.** Every operation is recorded on its host
  (`status.lastOperation`: action, who, when, outcome), with the person
  in `requestedBy` (`user:alice`, `token:admin`, `proxy:<name>`), and
  as `api.write` in the [audit log](#the-audit-log), whose `details`
  have the `action`, `force` (`true` or `false`) and, for an action
  that takes them, the `params` as JSON
  (`{"ip":"192.0.2.17","name":"mail.example.com"}`), also when a
  permission refuses the request (params that fail their checks are
  left out; a caller without `hosts.operate` is refused before the
  request is read, so its event has none of them). How it ended is an
  `operation.succeeded`, `operation.failed` or `operation.cancelled`
  event of the host controller. The change that requested it is in the
  Kubernetes audit log too, where your cluster keeps one (as made by
  meshi's ServiceAccount when it came through the API).
- **The ISP's rights.** A Hetzner Cloud token with Read permission makes
  power operations, `acquire-rescue`, `install`, `set-rdns` and the
  registration of the account's key impossible for that account: give an
  account the least it needs. A Read token is enough for an inventory
  that meshi only reads ([accounts](accounts.md#create-an-api-token)).

Rights that bypass the confirmation, such as `patch` on `meshihosts`
(the operation annotation, which also skips the name `acquire-rescue`
and `install` ask for, and `hosts.install`: with it an install erases
what the decision about the disks allows) and `patch` on
`meshihosts/status` (an operation under way, whose cleanup can reset a
server), deserve the same care as the `admin` role. Restrict them.

### Servers that wait in the rescue system

An `acquire-rescue` with `then=wait` [leaves the server in the ISP's
rescue system](hosts.md#a-server-that-waits-in-the-rescue-system), for
hours or for days. That system lets `root` in over SSH, on port 22 of the
server's public address, all the time:

- **The account's key opens it.** Whoever can read the account's key
  Secret is `root` on every server of the account that waits, and can read
  and write its disks. So it is on any server that has the key, but here
  no firewall and no settings of a system of yours stand before it. The
  ISP's own firewall, where it has one, does.
- **No password opens it.** The ISP makes a password for `root` as the
  rescue system is armed, and shows it in its console. Before the server
  stays, meshi turns password logins off in the SSH server of the rescue
  system and replaces `root`'s password by one that nothing matches. It
  then logs in once more, and looks at the ways to log in that the
  service offers. Where a password would still be taken, the server does
  not stay: the operation fails, and the server goes back to its disks.
  An install that [starts
  there](hosts.md#an-install-on-a-server-that-waits) goes on in that system
  and turns nothing on again. It does not start in one that nobody closed:
  it restarts the server into a fresh one, as on any other server. One that
  [keeps the data](hosts.md#keep-on-waiting) ends there instead, and restarts
  nothing.
  meshi tries no password there, its own nor the ISP's. Until this step,
  and in a rescue system that a failed operation left the server in,
  the ISP's password works.
- **An account may want all its servers there.** With
  [`acquisition.rescue.required`](accounts.md#servers-that-wait-in-the-rescue-system)
  a host is `Available` only while its server waits, so more servers wait,
  and for longer. Setting it starts nothing: a person moves each server
  there the first time, but for new ones where the account has meshi [take
  those](#new-servers-that-meshi-restarts). After a restart meshi [moves it
  back](#a-server-that-meshi-moves-back).
- **A new key of the account does not lock the old one out.** The rescue
  system was given the key that the account had, and keeps it until the
  server restarts. So the API and the UI refuse another key, or none,
  while servers of the account are there that do not let the new one in,
  unless the person says that they know (`force`), and the account lists
  the servers that may still let the old key in (`openToOldKey`; [another
  key while servers wait](accounts.md#another-key-while-servers-wait)),
  also those that a failed operation left in a rescue system, but not
  those whose install failed [while it
  wrote](hosts.md#when-it-fails-while-writing). A key that somebody
  changes in its Secret is not refused. The host says so within about 10
  minutes. After a key leaked, start every server that waits from its
  disks, switch it off, or move it to a fresh rescue system ([what meshi
  leaves at the ISP](#what-meshi-leaves-at-the-isp)).
- **meshi keeps logging in.** Every 10 minutes it logs in to look whether
  the server is there. Of a server that is not ready there and may still let
  an older key in it reads the host key only, and logs in again only once
  the account has that key again. It sends no secret but the
  proof of the key, to the host key that it recorded as it left the server
  there, and runs nothing. Another machine at the same address, or the
  server's own system, shows another host key, and gets no login. meshi knows
  the server's own system by the host keys that it showed before it was shut
  down, which are read without a login; they are fingerprints, and in no answer
  of the API. There is one
  exception, and only in an operation that somebody asked for: where the
  server is not there, and nobody has seen yet that another system runs,
  meshi logs in to an unknown host key with the account's key, as `root` or
  as the account's user, and asks what that system runs from. It sends no
  password there.
- **The account's password.** As long as the server may run the rescue
  system, meshi does not send it to a host key that it sees for the first
  time; this protection ends with the first check 5 minutes or more after a
  restart that somebody asked for, even if the ISP refused the restart or
  the rescue system ignored it, and then the account's
  `passwordToNewHostKey` decides.
- **On Hetzner Cloud**, which does not say which host key its rescue
  system has, that recorded key is the first one that the server showed,
  as for every `acquire-rescue` there.

Leave no server there that nobody needs there: switch it off, or start it
from its disks.

<a id="a-server-that-meshi-moves-back"></a>
**A server that meshi moves back.** Where the account has
`acquisition.rescue.required`, meshi asks the ISP by itself to shut a server down and
to start it into the rescue system, after it restarted while it waited there. Nobody
asked for that restart, so meshi says no wherever something is open:

- **Only its old system.** meshi moves a server only while that shows one of the host
  keys which meshi read right before it had the same system shut down. It reads them
  again right before it asks for the shutdown, and before a reset. A new system that
  somebody installed has other keys, unless they were copied.
- **Not after somebody took the server.** It is no candidate while its host is held,
  claimed, archived, `Missing` or in maintenance, its data is to be kept (somebody may be
  at work on it, and an install that keeps it needs no move), or its account
  is paused. Nor is it after that, or after anybody asked for a power action, a move or
  an install, or after meshi found another system on it, until meshi sees it wait again.
- **Only what this meshi saw itself.** It keeps in its memory when it last found each
  server waiting, and moves none back that it has not seen wait within 2 hours. So a
  database that you put back, a copy of one, a restored cluster or a clock that was set
  moves nothing: those say what was, and not what is. Nor does a virtual machine that
  was rolled back to a snapshot without its memory, as meshi starts anew there. A
  snapshot **with** its memory brings back what meshi remembered, too: pause the
  account before you go back to one, or restart meshi right after it.
- **At most 3 times in 24 hours for a server**, whatever became of the moves, and one
  server of an account at a time.
- **A clean shutdown.** It resets a server only where a decision says that everything on
  its disks may go, and never one that answers nothing. One that does not shut down runs
  on, and a person decides.
- **A person's request wins.** One that is asked for, or a host that is held or claimed
  in the same moment, takes the place of the move, up to the request to shut down.

What it cannot see: somebody who starts the server from its disks in the ISP's
console, and does not say so in meshi. That looks like a power cut, and meshi asks the
system to shut down again within minutes. So it is with a second meshi that has the
same ISP account, and with that account in two namespaces of one meshi. Two accounts of
one namespace with the same server meshi sees, and moves nothing back then. Leave such a
server alone (`hold`), and have one account of one meshi use an account at the ISP.

It opens nothing new to anybody. Whoever may patch `meshihosts/status` could make meshi
restart a server before, and can so now: with a `status.waiting` of their making, for a
server that this meshi saw wait. Each move is in the audit log as `operation.succeeded`,
`operation.failed` or `operation.cancelled`, with `requestedBy` `meshi` and `reason`
`restarted`.

<a id="new-servers-that-meshi-restarts"></a>
**New servers that meshi restarts.** With
[`acquisition.rescue.newServers`](accounts.md#new-servers-by-themselves) meshi has the
fresh system of a new server shut down and starts the server into the rescue system. Nobody
asked for that restart, and nobody has seen the server. So one mistake would take down a
server that somebody uses, and meshi says no wherever anything is open:

- **Somebody turned it on**, for this account, with `accounts.write` and `hosts.install`.
  Only the UI's dialog for a new account has it ticked, for whoever may install. No update
  turns it on anywhere.
- **Only a server that this meshi saw come.** It was not in one complete listing of the
  account and was in the next, both by this process and with the same credentials. The list
  of all servers that the account ever had is in the account's status, and is written before
  the hosts are. It keeps a server from being new; it makes none new. So a database that you
  put back, a cluster that is set back, another token, an account that is removed and added
  again, or a mark that somebody writes into a host's status restarts nothing.
- **Only a system that was made since.** The host keys of the system, its `machine-id` and
  its last start have to be younger than the last listing without the server, by the
  server's clock, which has to agree with meshi's to within 10 minutes. The key that it
  showed at the login has to be one of them. A system that ump installed, one that shows any
  sign of use, and one that says nothing of these is not new.
- **Only a system that nobody has logged in to.** meshi reads the system's own log of the
  logins over SSH and at the console, back to before the host keys were made, or, where an
  installer made these first, back to the system's [very first
  start](hosts.md#a-system-that-an-installer-made). A login that
  meshi does not know as one of its own makes the server somebody's, also one with the
  account's key. meshi reads the times, addresses and ports there, and keeps only their
  number and a hash. A log that does not go back that far, or does not have meshi's own
  login, proves nothing. A TCP port that answers beside SSH's may be another way in, so such
  a server is somebody's too. In a rescue system that the server is handed over in, a second
  port of the SSH service itself is none: its logins are in the same log.
- **Only the account's key**, as root. meshi sends no password to such a server, and a
  server with a login of its own is somebody's.
- **Only a system, and nothing else, on the disks**, as ump's look says it. The rule's
  decision covers what that look found.
- **It is asked again.** meshi logs in and looks at all of this once more right before the
  move, and again right before it asks for the shutdown, also where the ISP had it wait
  between the two. Every write of the move until then asks whether somebody has taken the
  server.
- **It is asked again after a restart**, when the server had waited in the rescue system: its
  old system runs then. meshi moves it back only where that system proves again that nobody
  has logged in. Where a person moves it back, nobody asks, and the server is that person's to
  decide about. An install by the rule's decision starts only on a server that waits, and
  ends where it finds the old system running.
- **It resets none**, whatever the decision says, starts none that is off, and tries no
  server twice.

What it cannot see: that you ordered a server with this key for something else, and have
not begun yet, or that you installed its system by hand from the rescue system, and have not
logged in to that yet. The rule for people is: do not order servers with this key that meshi is not
to have. It does not know of a second meshi, or another program, that uses the same ISP
account either. And it logs in to a new server for the first time, so it believes the
first host key that it sees, as in [every first login](#ssh-inspection): somebody who stands
between meshi and the server at that moment can answer in its place, and have meshi restart
a server that came within the last day. A server can say that it is new when it is not, and
harms itself. Whoever is root on the server can also change its log: that hides a login from
meshi, and costs that person their own system.

The host's history, an event and the audit log have the decision (`disks.decided`) and the
move (`operation.succeeded`, `operation.failed` or `operation.cancelled`, `requestedBy`
`meshi`, `reason` `new server`).

### What meshi leaves at the ISP

The public half of an account's key, in the ISP's key management. A sync
registers it for an account with `registerKey`, an `acquire-rescue` and
an `install` for any account ([the key at the
ISP](accounts.md#the-key-at-the-isp)). meshi removes none: not when the
account gets a new key, nor when the account is deleted. The private half
never goes there.

- **It opens nothing by itself.** Whoever holds the private half gets
  into a server only when somebody chose the key as they ordered it,
  armed a rescue system with it, in which the server [may
  wait](#servers-that-wait-in-the-rescue-system), or installed a system
  with it. Whoever
  can read the account's key Secret can log in as root to every server
  that was ordered with the key.
- **After a key leaked**, make a new one, remove the old one at the ISP
  by its name or fingerprint, and take it out of `authorized_keys` on
  the servers. As long as the old one is at the ISP, somebody may choose
  it for the next server.
- **Who decides which key goes there.** Whoever may change accounts
  (`accounts.write`, or `create` or `update` on `meshiaccounts`): they
  can give the account a key of their own, and have a sync register its
  public half. The ISP puts it on a server only when somebody chooses it.
  Its name says which account it is of, and the 8 digits at the end say
  which key; compare them with the fingerprint on the account's card.
  What meshi registers is the key in the Secret, whatever `status.ssh`
  says.
- **It is recorded.** For a key that a sync registered,
  `account.key.registered` in the [audit log](#the-audit-log) has its
  name and fingerprint. A key that an `acquire-rescue` or an `install`
  registered makes no such event: the operation is in the audit log, and
  the key is in the account's `status.keysAtISP`, with those of the
  syncs. `api.write` says who turned `registerKey` on or off, or changed
  the key.

### Archiving

Archiving a host needs only `hosts.update`, which `operator` holds. It
takes the host out of the hosts list, the capacity and the monthly
cost, and its account no longer owns it. An archived server can still
be billed: a Robot server you cancelled stays billed until its term
ends, and archiving cancels nothing at the ISP. So someone with
`hosts.update` can make a server that is still paid for vanish from the
cost. Archiving is reversible and recorded: **Restore** brings the host
back; `spec.archive` says who archived it, when and why; the host's
history has an `Archived` entry; the `api.write` audit event has the
reason; and the hosts page counts the archived hosts the ISP still
lists under the monthly cost (`Not counted: ...`). Check the archive
from time to time, as you would any cost report.

## Network exposure

| Port | Flag | Serves | Expose |
|---|---|---|---|
| 8080 (Service `meshi`, port 80) | `--api-bind-address` | the API, the UI, sign-in, `/healthz`, `/readyz` | through TLS only (port-forward, an Ingress) |
| 8081 | `--health-probe-bind-address` | `/healthz`, `/readyz` | inside the cluster (kubelet probes); `0` turns it off |
| 8082 | `--metrics-bind-address` | Prometheus metrics | to your monitoring only; `0` turns it off |

On 8080, everything under `/api/v1` needs a token or a session except
`/api/v1/openapi.yaml`, `GET /api/v1/auth/methods` and the sign-in
routes (`/api/v1/auth/login/...`, `/api/v1/auth/logout`, and
`/auth/login/<provider>` and `/auth/callback/<provider>` for providers).
These, `/healthz`, `/readyz`, the API description and the UI's static
files hold no inventory data. `/readyz` says `ok` or `not ready` there and
not why, whatever somebody adds to the request, and its checks run once a
second at most, however many ask. The names of the checks and their errors
are on 8081 and in the log. While sign-in sessions are off, the
sign-in and administration routes answer `404`.

Without Kubernetes, all three listen on `127.0.0.1` until the flags say
otherwise. With Docker Compose the first one listens in the container and
is published on `127.0.0.1` of the machine only, and the others are not
published.

meshi connects out to the Kubernetes API (never with `--database`), to the
PostgreSQL server that `--database` names, if it does (port 5432), to
each account's ISP API (HTTPS), to ump's storage (HTTPS) for OS
profiles, to hosts on the inspection port (SSH) when inspection is
configured, to servers in the ISP's rescue system (SSH, port 22), every 10
minutes to those that wait there, to a host on the port of its own login, and on the port whose
host key somebody asks for, to a host where somebody opens [a terminal](#the-terminal) (the replica
that answers the person connects), and to your identity providers (HTTPS) when sign-in is on.

## Known limits

These are known and documented, not bugs:

- **[A terminal](#the-terminal) is a shell.** While terminals are on, meshi can
  see who opened one and when it ended, not what they did, and what they left on
  the server stays when their right is gone. meshi recognises its own server only
  as far as [it can tell](#meshis-own-server).

- **Deleting a binding is not checked for escalation**, as in
  Kubernetes. A user-admin may disable, delete or unbind users whose
  grants they do not hold. That can lock someone out (denial of
  service), but gives nobody more; the last user-admin stays.
- **A provider session keeps the groups of its sign-in** until it ends,
  or until the user is signed out or disabled. A change at the provider
  applies at the next sign-in: within `sessions.absoluteTimeout` at
  most.
- **Sign-ins at the same time on several replicas** can leave more than
  `maxPerUser` sessions for a short time; the user's next sign-in trims
  them, and the clean-up does not.
- **After `publicURL` is removed**, the administration routes stay
  until meshi restarts; they then ignore cookies and refuse shared
  tokens.
- **An account's `existingSecret`** may name any Secret of the
  account's namespace that is not one of meshi's own: whoever may write
  accounts in a namespace controls its Secrets anyway.
- **Lowering `local.password.maxLength`** refuses longer existing
  passwords at sign-in until a reset.
- **Lockout as denial of service.** Anyone who knows a local user's
  name can keep that user locked, 10 attempts every 30 minutes. That is
  the cost of the lockout PCI DSS 8.3.4 asks for. Use provider users for
  people, whose lockout is the provider's, and local users for
  break-glass.
- **Throttles per replica.** The throttles live in each replica's
  memory, so several replicas allow more attempts; the lockout counter
  is shared.
- **Aggregated failures.** Past the first 10 a minute per address,
  failed tokens, cookies and cross-site refusals are recorded as a
  count.
- **A copied session cookie** works from anywhere until the session
  ends; meshi does not bind sessions to addresses.
- **An `http` loopback `publicURL`** has no `__Host-` cookies, and
  browsers do not keep cookies apart by port: any program serving on
  the same machine gets meshi's session cookie when the browser opens
  it, and can set meshi's cookies. For a local user such a cookie can only
  [end the session](#over-http-the-value-of-the-page); the session of a
  provider user or of a shared token it opens. Use such an address for a
  port-forward, or for a meshi on your own machine.
- **A password and one recovery code** are enough to sign in and to set
  up a new app. Do not keep them in one place.
- **The Ingress controller's access log** holds the query of
  `/auth/callback/<provider>` (`code`, `state`). The code is single-use,
  short-lived and useless without the PKCE verifier in the browser's
  sealed cookie; still, keep those logs private, or drop the query.
- **Changes made with kubectl** skip the API's rules; they are recorded
  as `auth.external-change`.
- **`logout: provider`** ends the session at the provider as a
  convenience; meshi's own session ends either way.
- **Renamed organizations and groups** on github.com and gitlab.com
  change what `auth.yaml` must name; meshi matches names, not IDs, for
  them.
- **Shared tokens** cannot be tied to a person; there are no personal
  API tokens yet ([roadmap](roadmap.md)).
- **An SSH password is one secret for many servers.** It cannot be held
  to meshi's addresses as a key can, and with `passwordToNewHostKey` it
  goes to the first host key a new server presents. Without it, it goes
  to the host keys inspections and acquisitions recorded, a first login
  with the key included: someone in the middle at that login gets the
  password later. Who may patch `meshihosts/status` can send it to a
  server of their own ([SSH inspection](#ssh-inspection)). The password of
  a [host's own login](#a-login-of-the-servers-own) opens one server and
  goes only to a host key that somebody confirmed. It cannot be held to
  meshi's addresses either.
- **A server that somebody deleted at the ISP** is `Missing` only after the
  account's next sync, up to 15 minutes later by default. Until then meshi
  reads the host key of whatever has its address
  ([a login of the server's own](#a-login-of-the-servers-own)).

## What meshi provides and what stays with you

meshi is not certified against any standard, and running it does not
make an installation compliant. It has controls that help with some
requirements of ISO/IEC 27001:2022 Annex A, ISO/IEC 27017 and PCI DSS
v4.0.1, and which you can show as evidence. The rest stays with you:

| Control | What meshi provides | What stays with you |
|---|---|---|
| Unique IDs: PCI DSS 8.2.1, 8.2.2; ISO/IEC 27001 A.5.16 | a person per session, named in every event; shared tokens as break-glass | turn the viewer token off, keep the admin token in a vault, alert on its use (`meshi_api_token_uses_total`), document the exception |
| Leavers: PCI DSS 8.2.5; ISO/IEC 27001 A.5.18 | disabling a user ends their sessions at once | disable the person at the provider and in meshi; disable rather than delete a provider user who still matches a `Group` binding |
| Inactive users: PCI DSS 8.2.6 | users become inactive after `users.inactiveAfter` (90 days), except the last person who can manage access ([user states](authentication.md#user-states)) | have a second administrator who signs in; watch meshi's log for `stays active: nobody else can manage access`; reactivate on request only |
| Access control and least privilege: PCI DSS 7.2.1, 7.2.2; ISO/IEC 27001 A.5.15, A.8.2, A.8.3 | roles per namespace; the binding rules; no escalation through the API | decide who gets which role where; limit Kubernetes rights in `meshi-system` |
| Access reviews: PCI DSS 7.2.4; ISO/IEC 27001 A.5.18 | users, bindings and last sign-in in the UI and with kubectl | review them every six months |
| System accounts: PCI DSS 7.2.5, 8.6.1–8.6.3 | long shared tokens, verifiers, rotation without a restart; `tokens.uiSignIn: false` keeps them out of the browser | no interactive use but break-glass, not in scripts in clear, rotated on a schedule |
| MFA: PCI DSS 8.4.1, 8.4.2, 8.5.1; ISO/IEC 27001 A.8.5 | TOTP for local users, with replay protection and no hint which factor failed; `requireMFA` for providers that send `amr` | MFA at the provider (Conditional Access, organization 2FA) |
| Passwords: PCI DSS 8.3.4, 8.3.6, 8.3.7, 8.3.9; ISO/IEC 27001 A.5.17 | the policy, with defaults at the floors and a WARNING below them | keep the defaults, or record why not |
| Resets: PCI DSS 8.3.3 | a reason on every reset, in the audit log | check the person's identity before a reset |
| Factors at rest: PCI DSS 8.3.2; ISO/IEC 27001 A.8.24 | Argon2id hashes for passwords and recovery codes; no provider tokens kept; sealed cookies | encryption at rest for Secrets in etcd; Vault later ([roadmap](roadmap.md)) |
| Session idle limit: PCI DSS 8.2.8 | 15 minutes idle for meshi's session | `maxAuthAge` or `prompt=login` on each provider, so that signing in again asks the person |
| Logging: PCI DSS 10.2; ISO/IEC 27001 A.8.15 | the [audit log](#the-audit-log) | collect, protect and keep it (PCI DSS 10.3, 10.5) |
| Time: PCI DSS 10.6; ISO/IEC 27001 A.8.17 | event times from the node's clock, in UTC | time synchronization on the nodes |
| Failures of controls: PCI DSS 10.7.2; ISO/IEC 27001 A.8.16 | `meshi_audit_write_errors_total`, `meshi_auth_provider_ready`, `meshi_auth_keyring_stale_seconds`, `meshi_auth_config_valid` | alerts on them, and a response process |
| Network security: ISO/IEC 27001 A.8.20, A.8.22 | the Host check, the NetworkPolicy of the chart | TLS at the Ingress; egress rules |
| Shared roles and responsibilities in the cloud: ISO/IEC 27017 | this table | put it into your responsibility matrix |
| Administrator operations in the cloud: ISO/IEC 27017 | confirmations, `force`, the record of every operation | procedures for power operations |
| Monitoring of cloud services: ISO/IEC 27017 | the audit log and the metrics | watch them |

## Reporting a vulnerability

Report vulnerabilities as [SECURITY.md](../SECURITY.md) says, not in
public issues.

## See also

- [Authentication](authentication.md): sign-in methods, roles and
  bindings, sessions, local users, identity providers, runbooks.
- [ISP accounts](accounts.md): credentials, rotation, SSH inspection
  setup.
- [OS profiles](profiles.md): the published ones and your own, the
  storage.
- [Installation](install.md): the chart, exposing the UI.
- [REST API](api.md#authentication-and-roles): authentication and
  errors.
- [Troubleshooting](troubleshooting.md#the-ui-does-not-sign-in):
  sign-in problems.
