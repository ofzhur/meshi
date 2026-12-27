<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Security

meshi holds the credentials of your ISP accounts, which can reset and
switch off your servers, optionally an SSH key or password that logs in
to them, and API tokens that let whoever has them do the same through
meshi. With sign-in turned on it also holds the sessions of the people
who use it, the password hashes and second factors of its local users,
and the keyring that signs the sessions. A flaw in it can matter a lot.
Please report one privately, never in a public issue, pull request or
discussion.

## Reporting a vulnerability

- **On GitHub:** [report a vulnerability](https://github.com/ofzhur/meshi/security/advisories/new)
  (the repository's Security tab, "Report a vulnerability"). The report
  is private: only you and the maintainers see it.
- **By e-mail**, if you cannot use GitHub: Oleg Zhurko <oleg@zhurko.de>.

Do not open a public issue for it, and do not send a fix as a public
pull request before a release has it: a public fix discloses the flaw
too. If you have a fix, put it in the report.

### What to include

- **What is affected:** the component (the controllers, the REST API,
  the web UI, the Helm chart, the container image, the packages) and
  meshi's version (`GET /api/v1/info` answers it, or `meshi version`, or
  the image tag of the Deployment `meshi`).
- **How meshi was set up**, where it matters: on Kubernetes, as a
  package, with Docker Compose or as a binary; the chart's values you
  changed, `--auth-mode`, how the API is exposed (port-forward, an
  Ingress, an authenticating proxy), whether SSH inspection is on.
- **How to reproduce it:** the steps, the requests, the objects
  (`MeshiAccount`, `MeshiHost`) as YAML.
- **What an attacker gains**, and what they need first: no access at
  all, the `viewer` token, rights in a namespace, network access to
  the API, control of a server in the inventory.

Leave out real tokens, passwords, SSH keys, server names and addresses;
placeholders and the documentation ranges (192.0.2.0/24,
198.51.100.0/24, 203.0.113.0/24, 2001:db8::/32) are enough.

### What happens then

You get an answer within a few days. A confirmed issue is fixed in a
new release and published as a GitHub security advisory once the
release is out; the advisory names you unless you prefer otherwise.
Please keep the issue to yourself until then.

## Supported versions

Fixes go into the latest minor release only, as a new patch release of
it. Older releases get no fixes: upgrade to the latest release
(`helm upgrade`, or the new package or image, see
[installation](docs/install.md)).

## Scope

In scope is what this repository ships:

- the `meshi` binary: the controllers (the sync worker, the host
  operations, SSH inspection), the REST API with its authentication and
  event stream, and the web UI it serves;
- sign-in, when `publicURL` turns it on: the sessions and their
  cookies, sign-in with identity providers, local users (passwords,
  TOTP, recovery codes, lockout, resets), roles and role bindings, the
  keyring and the audit log;
- the Helm chart (`charts/meshi`): its RBAC, the tokens Secret, its
  defaults;
- the container image built from this repository;
- the deb and rpm packages with their service, and the files for Docker
  Compose (`packaging`, `deploy/compose`): who can read or change the
  database's files, the rights of the service and of the container.

What counts is anything that lets someone, against what the
[security documentation](docs/security.md) says:

- read ISP credentials, SSH keys or API tokens, through the API, the
  UI, logs, events or the objects' status;
- change anything, or run an operation on a server, without a role
  that allows it in that namespace or the Kubernetes rights it needs,
  or with the `viewer` token;
- sign in as someone else, keep using a session after sign-out, a
  password reset, a disabled user or the end of its limits, or get past
  the second factor or the lockout;
- gain a role or a namespace that no binding gives, or create or change
  a role binding beyond what the API's escalation rules allow;
- read session secrets, password hashes, TOTP seeds, recovery codes or
  the keyring, or find any secret in the audit log;
- make meshi log in to a server whose SSH host key differs from the
  recorded one, or run anything on a server beyond the inspection's
  read-only commands and what somebody asked for who may;
- open a terminal on a server without all that [one
  takes](docs/security.md#what-it-takes), or keep one open past its end;
- attack the people using the UI (script injection, the token leaking
  to another site, framing);
- gain rights in the cluster through the chart's RBAC or meshi's
  ServiceAccount.

Out of scope here:

- **The ISPs' APIs and systems** (Hetzner Robot, Hetzner Cloud):
  report their flaws to the ISP. Tell us if meshi makes one worse.
- **[ump](https://github.com/ofzhur/ump)**, the library meshi uses to
  talk to the ISPs: report its flaws to ump, as [its security
  policy](https://github.com/ofzhur/ump/blob/main/SECURITY.md) says.
  If you are not sure which of the two a flaw is in, report it here.
- **Rights that are documented to give that power.** Whoever has the
  `admin` token, may patch `MeshiHost` objects, may write the Secrets
  of an account's namespace, holds the `user-admin` role, or holds the
  [rights in meshi's namespace](docs/security.md#rights-in-meshis-namespace)
  that equal full control can do what [security](docs/security.md) says
  they can; running with
  `--auth-mode none` without an authenticating proxy in front leaves
  the API open, as documented.
- **Kubernetes and third-party dependencies:** report their flaws to
  their projects. Tell us if meshi uses one in a way that exposes it.
