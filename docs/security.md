<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Security

meshi holds the keys to your servers: ISP credentials that can reset
them, and optionally an SSH key that logs in to them. This page says
where those secrets are, who can read them, who can make meshi act, and
how to narrow each of these down. To report a vulnerability, see
[the end of this page](#reporting-a-vulnerability).

## What is at stake

| meshi holds or can do | Who gets it |
|---|---|
| ISP credentials (Robot web service users, Cloud API tokens) in Secrets | meshi's ServiceAccount reads them; anyone who can read Secrets in the account's namespace |
| Power operations on every server of every account | the API's `admin` role; anyone who may patch `MeshiHost` objects |
| SSH keys for inspection, which log in to the servers | meshi's ServiceAccount; anyone who can read Secrets in the account's namespace |
| The inventory: addresses, prices, hardware with serial numbers, contract details | the API's `viewer` and `admin` roles; anyone who may read `MeshiHost` objects |
| Outbound HTTPS to each account's API URL, outbound SSH to the hosts | whoever can create accounts or write their Secrets decides where to |

The rest of this page goes through these one by one.

## API tokens

The API and the UI authenticate every request under `/api/v1` with a
bearer token (`Authorization: Bearer <token>`). There are two tokens,
one per role, in files under `--tokens-dir` (`/etc/meshi/tokens`):
`admin` and `viewer`.

### Where they come from

The chart creates the Secret `meshi-api-tokens` in `meshi-system`, with
a random token under `admin` and one under `viewer`, and mounts it at
`/etc/meshi/tokens`. Read a token with:

```console
$ kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d; echo
```

Anyone who can read Secrets in `meshi-system` can read the tokens.
Keep that right to the people who administer meshi.

A token of your own should be random and long: meshi takes a shorter
one, but logs `WARNING: the token is short and can be guessed` for a
token of fewer than 32 characters (`openssl rand -hex 24` makes one of
48).

### Rotating a token

Replace the token in the Secret:

```console
$ kubectl -n meshi-system patch secret meshi-api-tokens --type merge \
    -p "{\"stringData\": {\"admin\": \"$(openssl rand -hex 32)\"}}"
```

Kubernetes updates the mounted file within a minute or two, and meshi
re-reads token files when they change: no restart is needed. From then
on the old token is refused with `401`, and open event streams
(`GET /api/v1/events`) of the old token end too, within the 5-second
token check and the stream's next write or keepalive (25 seconds at
most); their reconnect gets the `401`. The UI then says `The API did
not accept the token any more. Sign in again.` and asks for the new
one.
Rotate when someone who knew the token leaves, and when a token may
have been exposed (pasted into a ticket, a terminal recording, a log).

### Turning a role off

An empty or missing file turns that role off: every token is refused
for it, and its open event streams end as after a rotation. To turn
off the viewer role, empty its key or remove it:

```console
$ kubectl -n meshi-system patch secret meshi-api-tokens --type merge -p '{"stringData": {"viewer": ""}}'
$ kubectl -n meshi-system patch secret meshi-api-tokens --type json -p '[{"op": "remove", "path": "/data/viewer"}]'
```

A chart upgrade keeps the Secret exactly as it is, so a role turned off
either way stays off ([the chart](helm.md#the-api-tokens)).

With both roles off, the API refuses every request; meshi says so in
its log at startup.

### What a token is and is not

- A token is shared: everyone with the admin token is `admin`. The
  operations they request are recorded with `requestedBy: admin`, not
  with a person's name. For accountability per person, run meshi behind
  an [authenticating proxy](#behind-an-authenticating-proxy) and keep
  its access log, or have people use kubectl, whose changes the
  Kubernetes audit log records with the user's name.
- The UI keeps the token in the browser tab's `sessionStorage`: it
  survives a reload and is gone when the tab closes. It is never put in
  a cookie, so other sites cannot make the browser send it.
- Tokens are compared in constant time.

## Roles

| Role | May |
|---|---|
| `admin` | everything: read, add, change and delete accounts (setting and rotating credentials included), label hosts, put them in maintenance, delete them, run every operation |
| `viewer` | `GET` only: the inventory, accounts (without credentials), the event stream |

A viewer asking for a change gets `403`. The viewer role still sees the
whole inventory, addresses and serial numbers included; hand it out as
you would read access to an asset list.

## Behind an authenticating proxy

`--auth-mode none` turns token checks off: every request is `admin`'s,
and `GET /api/v1/info` answers `"authMode": "none"`. Use it **only**
behind a proxy that authenticates people (single sign-on), and make
sure nothing but that proxy can reach meshi. Without the second part,
any pod in the cluster can call meshi's Service as admin. The chart
holds you to it: with `api.auth.mode: none` it refuses to render
unless `networkPolicy.enabled` is set and `networkPolicy.apiFrom` names
who may reach the API port (your proxy), or you set
`api.auth.allowUnrestrictedNone: true` because something else (a
service mesh's policy) limits who reaches meshi.

Do not port-forward to meshi in this mode: a port-forward skips the
proxy, and while it runs every program on your machine, and any web
page open in your browser (by DNS rebinding), can act as admin. The
chart's notes say to open the UI through the proxy.

A sketch with [oauth2-proxy](https://oauth2-proxy.github.io/oauth2-proxy/)
in front of meshi:

```yaml
# oauth2-proxy's container in its Deployment (namespace meshi-system)
containers:
  - name: oauth2-proxy
    image: quay.io/oauth2-proxy/oauth2-proxy:<version>
    args:
      - --http-address=0.0.0.0:4180
      - --upstream=http://meshi.meshi-system.svc.cluster.local:80/
      - --provider=oidc
      - --oidc-issuer-url=https://sso.example.com/realms/ops
      - --client-id=meshi
      - --redirect-url=https://meshi.example.com/oauth2/callback
      - --email-domain=*
      - --allowed-group=meshi-admins
      - --cookie-secure=true
      - --reverse-proxy=true
    env:
      - name: OAUTH2_PROXY_CLIENT_SECRET
        valueFrom: {secretKeyRef: {name: oauth2-proxy, key: client-secret}}
      - name: OAUTH2_PROXY_COOKIE_SECRET
        valueFrom: {secretKeyRef: {name: oauth2-proxy, key: cookie-secret}}
    ports:
      - containerPort: 4180
```

The Ingress for `meshi.example.com` points at oauth2-proxy's Service,
not at meshi's. Run meshi with `--auth-mode none` (see the [chart's
values](../charts/meshi/README.md)), and let only oauth2-proxy reach
meshi's API port:

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: meshi-api-from-proxy
  namespace: meshi-system
spec:
  podSelector:
    matchLabels:
      app.kubernetes.io/name: meshi
  policyTypes: [Ingress]
  ingress:
    - from:
        - podSelector:
            matchLabels:
              app.kubernetes.io/name: oauth2-proxy
      ports:
        - port: 8080
```

Check the labels with `kubectl -n meshi-system get pods --show-labels`
and adjust the selectors to yours. If Prometheus scrapes meshi's
metrics, allow its namespace on port 8082 in a second rule.

Everyone the proxy lets through is admin: there is no viewer in this
mode, so restrict the proxy to the people who may operate servers
(`--allowed-group` above). Scripts go through the proxy too (oauth2-proxy
accepts the identity provider's tokens with `--skip-jwt-bearer-tokens`).

A proxy that signs people in with a cookie can, depending on the
cookie's `SameSite` setting, let the browser send that cookie with
requests that a page on another site makes. `SameSite` does not help
against sibling host names: a page on `wiki.example.com` is the same
site as `meshi.example.com`, and the browser sends a `SameSite=Lax` or
`Strict` cookie with its requests. So meshi refuses itself changes
(any method but `GET`, `HEAD` and `OPTIONS`) that the browser marks as
coming from another origin, `Sec-Fetch-Site: cross-site` or
`same-site`, with `403`. Reads are not refused, but meshi sends no CORS
headers, so a page on another origin cannot read the answers, and the
CSP and `X-Frame-Options` below keep it from framing the UI. Browsers
too old to send `Sec-Fetch-Site` get no such check: keep the proxy's
cookie `SameSite=Lax` or `Strict` (oauth2-proxy:
`--cookie-samesite=lax`), and give meshi a host name whose siblings
you trust.

You can also keep token mode behind the proxy: the proxy decides who
reaches meshi, the token what they may do. Then the proxy must pass the
browser's `Authorization` header to meshi unchanged; oauth2-proxy's
`--pass-authorization-header` replaces it with the identity provider's
token, so leave that off.

## TLS

meshi serves plain HTTP on `--api-bind-address` (`:8080`). Bearer
tokens and, when you add accounts, ISP credentials and SSH private keys
travel in its requests, so never expose it without TLS:

- **port-forward** (`kubectl -n meshi-system port-forward svc/meshi
  8080:80`) is fine: the connection runs through the Kubernetes API
  server's TLS.
- **An Ingress** terminates TLS for everyone else, with a certificate
  from cert-manager or your own. Set `Strict-Transport-Security` there;
  meshi does not, as it does not see TLS.
- Inside the cluster, from the Ingress controller to meshi, traffic is
  plain HTTP. Use your service mesh's mutual TLS if your policy asks
  for encryption there too.

Serve meshi at the root of a host name of its own
(`https://meshi.example.com/`), not under a path of another
application: the UI's files are served from `/`, and a host name of its
own keeps other applications' scripts away from the token in the
browser's storage. [Installation](install.md) shows the Ingress.

## Browser security headers

Every answer carries:

| Header | Effect |
|---|---|
| `Content-Security-Policy: default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'` | The UI runs only scripts from meshi itself (no inline or third-party scripts), talks only to its own origin, and cannot be embedded in another page. |
| `X-Frame-Options: DENY` | No framing, for browsers that ignore `frame-ancestors`. |
| `X-Content-Type-Options: nosniff` | Files are used only as the type they are served as. |
| `Referrer-Policy: no-referrer` | Links out of the UI do not reveal meshi's address. |
| `Cache-Control: no-store` (API) | Inventory answers are not kept by browsers or proxies. |

The UI's hashed assets (`/assets/`) are cached for long, `index.html`
is revalidated on every load.

## Kubernetes RBAC

### What meshi's ServiceAccount may do

The chart grants meshi what its controllers and its API need, and no
more:

| API group | Resources | Verbs | Why |
|---|---|---|---|
| `infrastructure.cluster.x-k8s.io` | `meshiaccounts`, `meshihosts` | get, list, watch, create, update, patch, delete | The sync worker creates and updates hosts; the API creates, changes and deletes accounts and hosts. |
| `infrastructure.cluster.x-k8s.io` | `meshiaccounts/status`, `meshihosts/status` | get, update, patch | Syncs, operations and inspections write status. |
| `infrastructure.cluster.x-k8s.io` | `meshiaccounts/finalizers` | update | Making an account the owner of its hosts (owner references that block the account's deletion until they are gone). |
| `""` | `secrets` | get, create, update, patch, delete | Read the credentials and SSH key Secrets the accounts name; create, rotate and delete the Secrets the API manages. |
| `""`, `events.k8s.io` | `events` | create, patch | Events about accounts, hosts and operations, and about its leader election. |
| `coordination.k8s.io` | `leases` | get, list, watch, create, update, patch, delete | Leader election, in `meshi-system`. |

`helm get manifest meshi -n meshi-system` shows the exact roles.

**Secrets.** meshi reads a Secret only by name, when an account names
it, and never lists or watches Secrets: its cache holds none. But the
right to `get` Secrets is a right to read any Secret it can name. Where
the chart grants it cluster-wide, whoever can act as meshi's
ServiceAccount can read every Secret in the cluster. So:

- Treat `meshi-system` as a privileged namespace: only meshi's
  administrators may create pods there, exec into them or read Secrets
  there.
- Restrict meshi to the namespaces that hold accounts (next section).
- Enable encryption at rest for Secrets in your cluster; meshi's
  Secrets are ordinary Secrets.

### Restricting meshi to namespaces

`--watch-namespaces=infra,team-a` makes meshi watch those namespaces
only: accounts and hosts elsewhere are invisible to its controllers and
its API. Keep accounts in few, dedicated namespaces, not in the
namespaces of applications.

The flag narrows what meshi looks at, not what its ServiceAccount may
do: rights come from RBAC. To narrow those as well, grant meshi's rules
with a Role and RoleBinding in each watched namespace (and the lease
rule in `meshi-system`) instead of a ClusterRole. The [chart's
values](../charts/meshi/README.md) say what the chart does: with
`watchNamespaces`, it makes those Roles by itself. The API, too, keeps
to the watched namespaces: reads elsewhere find nothing, and changes,
deletions, syncs and actions on objects there answer `404`.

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
| `patch`, `update` `meshihosts` | request any operation by annotating a host, power operations on claimed hosts included (with `force`) |
| `patch` `meshihosts/status` | clear a host's recorded SSH host key, so that the next inspection trusts whatever key the server presents |
| `create`, `update` `meshiaccounts` | make meshi read any Secret of the namespace by name, use it as ISP credentials or as an SSH key, and inspect servers with it |
| `create`, `update` `secrets` in an account's namespace | change where meshi sends that account's requests ([the `url` setting](#the-url-setting-and-outbound-requests)) |
| `delete` `meshiaccounts` | remove an account and all its hosts from the inventory |
| `get` `secrets` in `meshi-system` | read the API tokens |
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
    resources: ["meshiaccounts", "meshihosts"]
    verbs: ["get", "list", "watch"]
```

## Secrets

| Secret | Namespace | Holds | Read by |
|---|---|---|---|
| `meshi-api-tokens` | `meshi-system` | the `admin` and `viewer` API tokens | meshi, from its mounted files |
| an account's credentials (`robot-main-credentials`) | the account's | `login`, `password` or `token`, optional `url` | meshi's sync worker and host controller, on every sync and operation |
| an account's SSH key (`robot-main-ssh`, type `kubernetes.io/ssh-auth`) | the account's | `ssh-privatekey` | meshi's host controller, for each inspection |

- **Never returned.** The API answers with the name of an account's
  Secret, never its contents. Credentials and SSH keys go into meshi
  (when you add or rotate them in the UI or the API), never out of it.
- **Never logged.** At debug level meshi logs each call to an ISP's API
  with its method, URL and answer status, never its headers, so never
  the credentials they carry; it never logs Secret data or private
  keys.
- **Managed Secrets.** Secrets the API creates are labeled
  `meshi.zhurko.de/managed-by: meshi` and `meshi.zhurko.de/account`, and
  owned by their account; they are deleted with it. Removing an
  account's inspection through the API deletes only the `<name>-ssh`
  Secret the API made, never the credentials Secret. Secrets you create
  are never changed or deleted by meshi.
- **Least privilege at the ISP.** For Hetzner Cloud accounts that only
  need the inventory, use a token with Read permission: power
  operations through meshi are then impossible, whatever happens to
  meshi. A Robot web service user has the rights of the web service,
  resets included. See [ISP accounts](accounts.md).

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
not offer it, so the admin token does not decide where meshi sends
requests. A rotation through the API keeps a `url` the Secret holds.
meshi takes only an absolute `http` or `https` URL with a host. So:

- Give create and update rights on Secrets and `MeshiAccount` objects
  in watched namespaces to trusted people only.
- Restrict meshi's outbound traffic to what it needs: DNS, the
  Kubernetes API, HTTPS to the ISP APIs (`robot-ws.your-server.de`,
  `api.hetzner.cloud`), and SSH to your servers' addresses on the
  inspection port. A NetworkPolicy matches addresses, not host names;
  at the least, deny meshi the link-local range (169.254.0.0/16) and
  the cluster's and your internal networks' ranges other than the
  Kubernetes API.

## SSH inspection

An inspection logs in to a host with the account's SSH key and runs
read-only commands ([what it runs](accounts.md#what-an-inspection-runs)).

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
([how](accounts.md#host-keys)). Who may patch `meshihosts/status` may
clear it, so keep that right with meshi's administrators.

**What a server can do to meshi.** Little: meshi asks for no
forwarding, no agent and no terminal, reads a bounded amount of output
and only parses it. A hostile server can feed meshi wrong hardware
facts, nothing more. It learns meshi's public key, not the private one.

**What the key can do.** One key logs in to every server of the
account. If it leaks, whoever has it logs in as the inspection user on
all of them. Hence:

- Prefer a **dedicated unprivileged user** to root. The inspection
  reads what an ordinary user may read on common Linux systems; give
  the user no sudo rights, and
  restrict the key in `authorized_keys` with `restrict` and
  `from="<your cluster's egress addresses>"`
  ([setup](accounts.md#2-authorize-it-on-the-servers)).
- With **root** (the default `user`), the same restrictions in
  `authorized_keys` apply, and a leaked key is root on every server of
  the account. Use root only where you cannot add a user.
- Use a key for meshi alone, not one of your people's, so that revoking
  it touches nothing else.

What an inspection records (CPU, memory, disks with model and serial
number, network interfaces with MAC addresses) is in the host's status,
readable by everyone who can read the inventory.

## Operations: blast radius and safety rails

`power-off`, `power-off-hard`, `reboot` and `reset` on a production
server are an outage of that server. Bulk actions in the UI can do this
to many hosts at once. meshi's safety rails:

- **Nothing destructive by itself.** A sync never switches power;
  servers that vanish from a listing become `Missing`, they are not
  deleted; inspections only read.
- **Claimed hosts need `force`.** A power operation on a host that a
  cluster machine holds is refused unless the request says `force`: the
  API answers `409`, and a request by annotation fails without
  touching the server.
- **Confirmation in the UI.** The UI asks before it switches a server
  off or reboots it, and for `power-off-hard` and `reset` you type the
  host's name. It asks before every bulk power action, and before it
  sends `force` for a claimed host. The dialogs that switch off or
  reboot open with the focus on **Cancel**, so a stray Enter closes
  them instead of confirming.
- **No second reboot.** A `reboot` or `reset` that meshi was running
  when it stopped is not sent again by the next leader; it ends
  `Failed` (`interrupted: ...`) for you to check the server.
- **The viewer role** cannot request anything. Hand the admin token only
  to people who may switch servers.
- **Paused accounts** run no operations.
- **A record.** Every operation is recorded on its host
  (`status.lastOperation`: action, who, when, outcome), and the
  change that requested it is in the Kubernetes audit log, where your
  cluster keeps one (as made by meshi's ServiceAccount when it came
  through the API).
- **The ISP's rights.** A Hetzner Cloud token with Read permission makes
  power operations impossible for that account.

Rights that bypass the UI's confirmation, such as `patch` on
`meshihosts` (the operation annotation), deserve the same care as the
admin token.

## Network exposure

| Port | Flag | Serves | Expose |
|---|---|---|---|
| 8080 (Service `meshi`, port 80) | `--api-bind-address` | the API, the UI, `/healthz`, `/readyz` | through TLS only (port-forward, an Ingress) |
| 8081 | `--health-probe-bind-address` | `/healthz`, `/readyz` | inside the cluster (kubelet probes) |
| 8082 | `--metrics-bind-address` | Prometheus metrics | to your monitoring only; `0` turns it off |

On 8080, everything under `/api/v1` needs a token except
`/api/v1/openapi.yaml`. `/healthz`, `/readyz`, the API description and
the UI's static files are open; none of them holds inventory data.

meshi connects out to the Kubernetes API, to each account's ISP API
(HTTPS), and to hosts on the inspection port (SSH) when inspection is
configured.

## Reporting a vulnerability

Report vulnerabilities as [SECURITY.md](../SECURITY.md) says, not in
public issues.

## See also

- [ISP accounts](accounts.md): credentials, rotation, SSH inspection
  setup.
- [Installation](install.md): the chart, exposing the UI.
- [REST API](api.md#authentication-and-roles): authentication and
  errors.
- [Troubleshooting](troubleshooting.md#the-ui-does-not-sign-in):
  sign-in problems.
