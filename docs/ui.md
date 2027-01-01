<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Web UI

meshi serves a web UI on the same port as its API: the inventory of
hosts, their pages, the ISP accounts, the OS profiles and, with sign-in
sessions, the administration of who may sign in. The UI is a view of the
same `MeshiHost`, `MeshiHostDisks`, `MeshiAccount` and `MeshiOSProfile`
objects that kubectl and the [REST API](api.md) show: what you change in
the UI, kubectl sees, and the other way round. This page is a tour of it. How to reach the UI
(port-forward, Ingress, a proxy) is in [installation](install.md);
what the hosts and accounts are, in [concepts](concepts.md); how
sign-in works and how to set it up, in
[authentication](authentication.md).

The examples use the accounts `robot-main` (`hetzner-robot`) and
`cloud-main` (`hetzner-cloud`) in the namespace `default`. The
screenshots show made-up servers, made-up people and the development
server's fake identity providers.

## Signing in

The sign-in page depends on how meshi is set up
([sign-in methods](authentication.md#sign-in-methods)):

- After a new install, with the chart or without Kubernetes, it asks for a
  user name, a password and the code of an app ([the first
  sign-in](install.md#the-first-sign-in)), and with `api.auth.publicURL` it
  offers the identity providers, local users and the token that are set up;
  it makes a sign-in session
  ([below](#with-sign-in-sessions)).
- With shared tokens alone it asks for an API token
  ([below](#with-an-api-token)).
- With `--auth-mode none` there is no sign-in page
  ([below](#behind-an-authenticating-proxy)).

Under the sign-in card, the page says where meshi comes from: `meshi
by Oleg Zhurko` and **Source on GitHub**, as in the
[footer](#the-footer), without the version.

While the UI asks the API who you are, it shows `Connecting to
meshi…`. When the API does not answer, or answers with an error, it
says `Cannot reach the meshi API` with the reason, and **Try again**.
[Troubleshooting](troubleshooting.md#the-ui-does-not-sign-in) helps when
signing in fails.

### With an API token

![The sign-in page: Benihime at the console of the datacenter's mission control, and the API token form](images/ui-sign-in.png)

Paste a token into **API token** and choose **Sign in**. The UI checks
the token with the API and opens the hosts page. Where the chart sets shared
tokens up, one per role is in the Secret `meshi-api-tokens`:

```console
$ kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d; echo
```

[Without Kubernetes](install.md#a-token-for-a-script), `meshi token show
admin` prints it, where there is one.

- The `admin` token may do everything with hosts and accounts; the
  `viewer` token may only look ([roles](#roles-and-what-you-may-do)).
  Neither manages who may sign in.
- The token is kept for this browser tab only (`sessionStorage`): it
  survives a reload and goes when the tab closes. A new tab asks again.
  meshi sets no cookie.
- **Sign out** (the arrow at the right of the top bar) forgets the
  token at once.
- With the `admin` token the hosts page has a note at the top: `This is the
  shared admin token: no name, no second factor.`, and below it how people
  get accounts of their own on this meshi. It names the one thing to change:
  the flag and the file it goes to, or the value of the Helm chart, or HTTPS
  and an `auth.yaml`. It goes by the address of the page too: at an `http`
  address of the network nobody could sign in afterwards, so it asks for
  HTTPS first. With a database on a PostgreSQL server it says that every
  machine with a meshi on it needs the same. Where people have accounts
  already, it says how the first person gets in. **×** closes it for good
  in this browser. The badge `admin` beside **Sign out** opens the same
  text.
- For a token the API does not take, the form says `The API did not
  accept this token. Check that it is the admin or viewer token of
  this meshi.`
- When the token is rotated or its role turned off while the UI is
  open, the UI signs out and says `The API did not accept the token
  any more. Sign in again.`

### With sign-in sessions

![The sign-in page with sign-in sessions: a button per identity provider, the local user form, and Use an API token folded below](images/ui-sign-in-sessions.png)

With sign-in sessions the page says **Sign in to meshi** and
offers what is turned on, from the top:

- A button per identity provider, such as **Sign in with Google**. It
  goes to the provider and comes back signed in.
- **User name** and **Password** of a [local
  user](authentication.md#local-users), and **Sign in**.
- **Use an API token**, folded: the token form. meshi makes a session
  of the token and the UI forgets the token. `api.auth.tokens.uiSignIn:
  false` hides it, and it is not there where no shared token is set, as in
  a new meshi without Kubernetes;
  without providers and local users the form is shown open. When nothing
  is set up, the page says `Nobody can sign in here yet`
  ([what to do](authentication.md#troubleshooting)).

meshi keeps the session on the server and gives the browser an
`HttpOnly` cookie; the UI never sees it. The session ends after
15 minutes without activity and 8 hours after signing in, with the
chart's defaults ([sessions](authentication.md#sessions)).

A local user's sign-in goes through its steps on the same card:

1. **User name** and **Password**.
2. **Two-factor authentication**: the 6-digit code from the
   authenticator app, and **Verify**. **Use a recovery code** asks for
   one of the recovery codes instead. After signing in with one, **Phone
   lost? Set up a new app now** says how many are left and offers to set
   up a new app at once, without another code, and until when; **Not now**
   closes it. The first code of the new app has to come within ten minutes.
   When the time is over the dialog says so, and what is left to do.
3. At the first sign-in, when two-factor authentication is required and
   not set up yet, **Set up two-factor authentication** comes instead:
   scan the QR code with an authenticator app, Google Authenticator or any
   other, or type the secret shown under it, then enter the app's code and
   **Confirm**. The page says what Google Authenticator does with its codes
   ([where the codes are](authentication.md#where-the-codes-are)). When the
   clocks of the phone and of meshi differ, it says how far, and what time
   meshi has. A set-up from the account menu takes ten codes; after that it
   says so and starts again. **Save your recovery codes** follows: ten codes, shown only
   this once, with **Copy** and **Download**, and where to keep them.
   **Continue** is on once **I have saved these codes** is ticked.
4. With a temporary password (a new user, or after a reset) or an
   expired one: **Choose a new password**. The rules are listed under
   the field, such as `12 to 128 characters` and `At least one letter
   and one digit`; a password the API refuses lists the rules it broke.

A failed step starts again at the name and never says which part was
wrong: `Sign-in failed. Check your user name, password and code.`, with
the lockout settings ([what a failure
says](authentication.md#signing-in-and-what-a-failure-says)). Too many
failures say `Too many failed sign-ins. Try again in 12 minutes.` A step
left open too long, or started in another tab, says `The sign-in took
too long, was started in another tab, or the account was changed
meanwhile. Sign in again.` The last is so when somebody resets your
password in that minute, say.

When a provider's sign-in fails, the page says why at the top, with a
reference for the administrator when meshi has one. For example:

| Sentence | Why |
|---|---|
| `You signed in, but you have no role in meshi. Ask an administrator for access and give them this reference: …` | no binding names the person (`no_access`) |
| `Your account is not in an organization, domain or group allowed here.` | the provider's restrictions (`restricted`) |
| `This installation requires multi-factor authentication. Sign in at your provider with MFA.` | `requireMFA` or `requireACR` did not pass (`mfa_required`) |
| `Your email address is not verified at Google. Verify it there, then try again.` | an unverified email where one is needed |
| `Sign-in with Keycloak failed. Try again, or ask an administrator.` | the provider did not answer, or answered with an error |

The reference is the request ID: a user-admin finds it in the audit
log (`auth.login.failure`) and in meshi's log.
[Troubleshooting](authentication.md#on-the-sign-in-page) has every
code and what to check.

Sessions belong to the host of `publicURL`. Opened at another address,
such as a port-forward to an installation whose `publicURL` is its
Ingress, the page offers the token form and `If you have an account, sign
in at https://meshi.example.com`. An `http` publicURL leads every computer to
itself, so from another one the page has no link to it: it says that accounts
work there on the machine that runs meshi, and how one gets there ([sign-in
over http](authentication.md#sign-in-over-http)). With an `http` publicURL, `localhost`,
`127.0.0.1` and `[::1]` with its port offer the same sign-in with a
password, and a person signs in at each they use. Without Kubernetes and
without an `auth.yaml` any port of theirs does, as behind a tunnel. A token typed at another
of them than `publicURL`'s stays in its tab. For identity providers the
page has a link to `publicURL` there: `Sign in with GitHub at
http://localhost:8080`.

Over `http` a local user's sign-in belongs to its tab
([why](authentication.md#sign-in-over-http)). A new tab takes it over from
another open one of the same address. When there is none, it says `On an
http address a sign-in belongs to the tab it was made in. Sign in again in
this one.`

### When a session ends

A session that ends while the UI is open brings back the sign-in page
with the reason, such as:

- `You were signed out after 15 minutes without activity.`
- `Your session reached its time limit. Sign in again.`
- `Your session was ended. Sign in again.` (a user-admin ended it)
- `Your password or two-factor authentication was changed. Sign in
  again.`
- `Signing in now needs a second factor. Sign in again to set it up.`
- `The API token was replaced. Sign in with the new one.`

[Sessions](authentication.md#sessions) lists every reason.

Two minutes before the idle limit (or at half of a shorter limit) the
UI asks:

> **You will be signed out soon**
>
> meshi signs you out after 15 minutes without activity.
>
> You will be signed out in 1:59.

**Stay signed in** keeps the session; **Sign out** ends it. Over an open
[terminal](#a-terminal-on-the-server) it is a line and not a dialog. Keys,
clicks, scrolling and touches count as activity, in any tab of the
browser; the UI tells meshi at most every 30 seconds. Live updates and
reads in the background do not count, so a tab nobody looks at is
signed out.

When meshi cannot check sign-ins for a moment (`503
auth_unavailable`, for example while its secret store does not
answer), the session stays: a note at the bottom of the page says
`meshi cannot check sign-ins right now; retrying`, and the UI tries
again.

### When meshi asks for your second factor again

Being signed in is not enough to let somebody in or to give a right. When
you save a role binding, create, enable or reactivate a user, or reset
somebody's password or app, and your last code is older than 15 minutes, a
dialog opens above what you are doing. It says what it is for:

> **Enter a code from your app**
>
> To create a user, meshi asks again for your second factor: being signed
> in is not enough to let somebody in or to give a right. After that it
> does not ask again for a while.

- Type the 6 digits that your app shows now, and **Continue**: the change
  goes through, and nothing you typed before is lost.
- **Cancel** changes nothing. The dialog below stays open with what you
  typed, and says `Nothing was changed: this needs a code from your
  authenticator app, and you gave none.`
- `This code was used already. Wait for the next one.`: a code works once,
  also the one of the sign-in. After a wrong code the dialog says so, and
  how many failed attempts lock an account. After as many in one session it
  takes no code there any more, and asks you to sign in again.
- **Without your phone**, sign in again with a recovery code, and set up a
  new app then. A recovery code does not count in this dialog.

People of an identity provider sign in there again instead, when their
sign-in is older than that: the dialog **Sign in again** opens the provider
in a new tab, and this page waits. The new tab says `You are signed in
again as …` when it is done; the page before goes on by itself, and you can
close the new one. When you sign in there as somebody else, nothing is
changed, and the first page offers to load itself anew. When the provider
tells of no second factor this time, the new tab says so, and the first page
goes on as for everybody whom meshi cannot ask.

meshi asks also when you delete a person of an identity provider who is
disabled or inactive: the provider can sign them in again after that, as
somebody new. It asks for no other delete.

meshi asks before [a terminal on a server](#a-terminal-on-the-server) too. That page
has a field of its own for the code.

Your other tabs of meshi do not ask again, nor one that you open later. A
page that you load anew does, when no other tab of meshi is open. Who is
asked, and who is not, is in
[authentication](authentication.md#asking-again-for-the-second-factor).

### Behind an authenticating proxy

With `--auth-mode none` (meshi behind a proxy that signs people in)
there is no sign-in page and no **Sign out**: everyone the proxy lets
through is `admin`. [Authentication](authentication.md#auth-mode-none-behind-oauth2-proxy)
explains when that is safe and how the proxy names people in the audit
log.

## The top bar

Every page has the same bar at the top:

- **Hosts**, **Accounts**, **OS profiles** and **Archive**, the lists.
  The logo goes to the hosts too. **Administration** follows for a user-admin
  ([administration](#administration)).
- **Namespace**, once you work with several
  ([one namespace](#one-namespace)): `All namespaces` or one of them.
  The list holds the namespaces you may read: with access to all of
  them, the manager's default namespace and every namespace that has
  accounts, hosts or OS profiles. The choice is in the page's address
  (`?namespace=default`) and stays as you move between pages; choosing
  another namespace on a host's page goes back to the hosts list.
- The live indicator: whether changes arrive as they happen
  ([live updates](#live-updates)).
- `read-only`, when you may change nothing in any namespace (a viewer).
- The theme switch ([themes](#themes)). meshi's version is in the
  [footer](#the-footer).
- With a token kept in the tab: the token's role, `admin` or `viewer`,
  and **Sign out**. With a session: the user menu.

### One namespace

meshi keeps accounts, hosts and OS profiles in one namespace unless you
want more ([install](install.md#one-namespace-or-several)). While all
those you may read are in one namespace, the UI leaves namespaces out:

- the top bar has no **Namespace** list, and the pages ignore
  `?namespace=` in their address;
- adding an account or an OS profile asks for no namespace: it goes
  into the default one (or the one where you may add accounts, if that is
  another);
- account cards, the hosts table, the list of your OS profiles, a
  host's page and its path above the title show no namespace; the `read-only` badge names none, and your
  roles in the user menu leave out "in all namespaces" (a role in
  named namespaces keeps them: `operator in default`);
- the **Role bindings** and **Roles** pages leave out their
  **Namespaces** column (**Role bindings** keeps it while a binding
  names namespaces);
- a role binding made in the UI is for every namespace, also those
  added later ([authentication](authentication.md#bindings-when-meshi-has-one-namespace)).

A host's page keeps its address, `/hosts/<namespace>/<name>`. The UI
shows namespaces as soon as you may read accounts, hosts or OS profiles
in a second namespace, or when meshi runs with `multiNamespace` on. The
screenshots with sign-in sessions show several namespaces, `default`
and `team-b`; the others show one.

### The user menu

![The user menu of a local user: name, how she signed in, her roles per namespace, when the session ends, and the items Your sessions, Change password, Two-factor authentication and Sign out](images/ui-user-menu.png)

The button shows your initials (a key for a token's session), your name
and your highest role. The menu says:

- how you signed in: `Local user`, `Signed in with Google`, `API token
  (admin)`;
- your roles per namespace, such as `operator in default; viewer in
  team-b`;
- when you signed in and when the session ends at the latest;
- for a shared token, that it has no name and no second factor.

Its items:

- **Your sessions**: where you are signed in, with the address, when
  you signed in, the last activity and when each ends at the latest.
  The current one is marked `This session`; **End** ends another.

  ![Your sessions: two sessions of the same user, the current one marked, and End on the other](images/ui-own-sessions.png)

- **Change password** (local users): the current password, the new one
  twice, and the code with two-factor authentication on. Your other
  sessions end.
- **Two-factor authentication** (local users): set it up when it is
  off; when it is on, **Make new recovery codes** (the old ones stop
  working) or **Move to a new authenticator app**. Both ask for the
  password and a code first. **Use a recovery code** takes one of those in
  place of the app's code; it is used up at once.
- **Accounts for people…** (the shared `admin` token): how people get
  accounts of their own on this meshi.
- **Sign out** ends this session on the server.

## The footer

Every page ends with a line that says where meshi comes from, such as
`meshi v0.1.0 by Oleg Zhurko · Source on GitHub`:

- meshi's version. A release links to its page on GitHub
  (`https://github.com/ofzhur/meshi/releases/tag/v0.1.0`); a build
  between releases, such as `v0.1.0-3-gabc1234`, or `dev`, has no link.
- Its author, Oleg Zhurko.
- **Source on GitHub**: meshi's repository,
  [github.com/ofzhur/meshi](https://github.com/ofzhur/meshi).

The links open in a new tab, and GitHub does not learn meshi's address
from them ([browser security headers](security.md#browser-security-headers)).
The sign-in page shows the same line under its card, without the
version.

## The hosts page

![The hosts page filtered to Hetzner Robot hosts that are Available, sorted by memory: summary cards, the filters with their chips, and the table](images/ui-hosts.png)

The hosts page (`/`) is the inventory: every server of the accounts in
the chosen namespace but the archived ones. The count at the top right says how many hosts
there are, or how many match the filters (`Matching: 7 hosts`).

Above the table the page may ask **what `Available` is to mean** in an account.
It asks once for each account that nobody has answered for, and only people
who may change that account: `In this account Available does not mean that a
server is ready for an install: it may run its own system, or be off.`

- **Have them wait in the rescue system…** opens the account's dialog at
  [the box for it](#editing-an-account). Nothing changes before you save.
- **Leave it as it is** changes no host, and the question is gone. Where
  somebody else has answered meanwhile, their answer stays, and the UI says
  so. The focus goes on to the next question, or to the heading of the page.

It asks about three accounts at most, and says how many more there are on
the [accounts page](#accounts), where each account's card asks too
([servers that wait in the rescue
system](accounts.md#servers-that-wait-in-the-rescue-system)).

### Summary cards

- **Hosts**: how many, how many are on, off or of unknown power, and a
  bar and a count per phase. The phases are buttons: choose one to
  filter the table by it, again to stop. Several can be on at once.
  Archived hosts are not counted; `2 archived` after the phases leads
  to the [archive](#the-archive). `3 not acquired` counts the hosts
  their account's [acquisition](hosts.md#acquisition) keeps from being
  `Available`, and leads to them. `31 servers wait for a decision about
  their disks` counts the hosts whose disks somebody is to [decide
  about](hosts.md#what-happens-to-a-servers-disks), and leads to them.
  `Missing` hosts are not counted, but the list shows them too, with
  their phase. `Rescue system: 9 ready, 1 moving, 2 not there` counts the
  servers that somebody moved to the ISP's rescue system, and those whose
  account wants them there; each number leads to its hosts. Of the
  `Available` hosts the bar has only those in green whose servers [are ready
  there](#available-in-two-forms). The count is green where all of them are,
  and hovering over it says how many.
- **Capacity**: cores, threads, memory and disk of the hosts that are
  neither archived nor `Missing`.
- **Monthly cost**: the prices of the hosts that are neither archived
  nor `Missing`, added up per currency; a price you set wins over the
  provider's, and hourly prices count 730 hours. Under the totals, `3
  hosts without a price` counts the hosts that have none (Robot states
  no prices); set them on the hosts' pages. `Not counted: 1 archived
  host the ISP still lists` warns of archived servers the ISP may still
  bill.
- **Accounts**: how many are ready, and how many fail. It links to the
  accounts page.

### The table

Each row is a host. The **Host** column shows the host's title, which
is the server's name at the provider, and under it the host's object
name (`robot-main-2345678`, where it differs from the title) and the
server's ID, with a colored dot for the phase, a wrench for a host in
maintenance and a spinner while an operation is pending or running.
Where the server's name is empty, as for a Robot server without a
name, the title is the object's name, which then shows once. Two hosts
can have one title, when two accounts each have a server of that name;
the object's name tells them apart
([host names](hosts.md#host-names-and-server-names)). The other
columns:

| Column | Shows |
|---|---|
| Phase | `Pending`, `Available` ([in two forms](#available-in-two-forms)), `Maintenance`, `Held`, `Claimed` or `Missing`; on a [held host](hosts.md#held-hosts-and-release), also one that is `Missing`, hover over it to see who holds it and why; beside it [what the host waits for, or what its server runs](#the-words-beside-the-phase); archived hosts are on the [archive](#the-archive) |
| Power | `on`, `off` or `unknown` |
| Account | the host's account |
| Provider | the ISP and its product, `Hetzner Robot` or `Hetzner Cloud`, after the ISP's mark: its initial in a plain badge, `H` for Hetzner |
| Product, Location | from the provider's listing |
| IPv4, IPv6 | with a button that copies the address; IPv6 is hidden until you show it |
| CPU | the model, and the cores (`8 cores`, `8c / 16t` with threads, `4 vCPU (shared)` on a cloud server) |
| Memory, Disks | from the hardware facts; `—` until meshi knows them. Under the disks, [what is on them](hosts.md#what-is-on-the-disks) in a sentence, once meshi looked |
| Price | per month, or per hour where the provider bills by the hour; a pencil marks a price you set ([your price](hosts.md#your-price-and-your-date)) |
| Last seen | when a listing last had the server |

- Choose a host's title, or anywhere in its row, to open its page.
- Without a sort of your own, the hosts come by namespace, then by
  title, ignoring case, then by object name: the API's order.
- Choose a column's header to sort by it, again to reverse the order,
  a third time to stop. Hold Shift while you choose a header to sort
  by a second column too. **Host** sorts by the title, then by the
  object name; **Provider** sorts by the name it shows.
- **Columns** shows and hides columns; **Reset to default** brings the
  default set back. The choice is kept in this browser.
- Below the table: which rows you see (`1–50 of 120`), **Rows per
  page** (25, 50, 100 or 250; 50 at first, kept in this browser) and
  the arrows to the previous and next page.

### Available, in two forms

`Available` is green only where the server is ready for an install right
now: it [waits in the ISP's rescue
system](#a-server-that-waits-in-the-rescue-system). It is grey for every
other host, whose server runs its own system, has empty disks or is off.
Both may be installed on. The words beside the phase say which it is.

An account can want [all its servers in the rescue
system](accounts.md#servers-that-wait-in-the-rescue-system). Its hosts are
`Pending` in place of the grey `Available`.

### The words beside the phase

A host that waits for something says so in a few words beside its phase,
in the table and at the top of its page. Hover over them for the whole
reason. Choose them to get to the part of the host's page with the next
step.

| Words | What the host waits for | They lead to |
|---|---|---|
| `reading its details` | meshi has not read the server's details at the ISP yet. You do nothing | |
| `moving to the rescue system` | Somebody asked that its server wait there, and it is on its way | the panel **Rescue system** |
| `waits to move to the rescue system: it is next`, `...: 2 moves are before it` | The same, and the move waits for [its turn](hosts.md#one-move-after-another) | the panel **Rescue system** |
| `restarted, not moved back yet` | Its server waited there and restarted, and meshi decides within a minute or two whether it [moves it back](hosts.md#when-a-server-that-waits-restarts) | the panel **Rescue system** |
| `restarted, moving back to the rescue system`, `restarted, waits to be moved back: it is next`, `...: 2 moves are before it` | Its server waited there and restarted, and [meshi moves it back](hosts.md#when-a-server-that-waits-restarts) by itself | the panel **Rescue system** |
| `a new server, moving to the rescue system`, `a new server, waits to move to the rescue system: it is next`, `...: 2 moves are before it` | It is a [new server](hosts.md#a-new-server-that-meshi-moves-there-by-itself), and meshi moves it there by itself | the panel **Rescue system** |
| `look at it first` | The server [was there before](concepts.md#servers-that-were-there-before) its account's acquisition was turned on, and nobody has looked at it | [the next step](#servers-that-were-there-before) |
| `looked at: take it or leave it alone`; `looked at: make it ready or leave it alone` where the account wants its servers in the rescue system | The same, and somebody has looked at it | [the next step](#servers-that-were-there-before) |
| `a new server: meshi makes it ready by itself` | The server came to an account that has meshi [take its new servers](accounts.md#new-servers-by-themselves). meshi has to log in first and see that it is one. You do nothing | the panel **Rescue system** |
| `a new server, but off: switch it on at the ISP` | The same, and the server is off. meshi switches it on at no time; switched on with meshi it is yours | the panel **Rescue system** |
| `waiting for acquisition`, `acquiring`, `acquisition failed`, `ruled out` | Its [acquisition](hosts.md#acquisition) | the panel **Acquisition** |
| `does not answer in the rescue system` | Its server was left in the ISP's rescue system, and [nothing answers there](#a-server-that-waits-in-the-rescue-system) | the panel **Rescue system** |
| `the move to the rescue system failed` | Beside `Pending`, where its account wants its server there: the last move failed. Hover over the words for why | the panel **Rescue system** |
| `not in the rescue system` | Beside `Pending`: its account wants its server there, and somebody is to [make it ready](#a-server-that-waits-in-the-rescue-system) | the panel **Rescue system** |
| `cannot wait in the rescue system` | The same, and the server has no IPv4 address: leave it alone | the panel **Rescue system** |
| `decide about its disks` | Somebody is to [decide about its disks](hosts.md#what-happens-to-a-servers-disks) | the panel **What happens to its disks** |
| `its data is to be kept` | A decision [keeps its data](hosts.md#keeping-the-data), so the server is for nobody else | the panel **What happens to its disks** |
| `in the rescue system: no install there keeps its data`; `no install in the rescue system keeps its data` where the server is not ready there | The server's data is to be kept, and its old system [did not shut down before](hosts.md#keep-on-waiting), as far as meshi knows, or nobody made it ready. Start it from its disks, and install once its system runs | the panel **Rescue system** |
| `decided, not free for others` | Somebody decided about its disks, but not that others may use the server | the panel **What happens to its disks** |
| `ready in the rescue system`; `ready in the rescue system, not free for others` where somebody decided for an install of their own only | An install: its server [waits in the ISP's rescue system](#a-server-that-waits-in-the-rescue-system) | the panel **Rescue system** |
| `runs its own system`, `is off`, `not in the rescue system`, `being acquired through the rescue system` | Nothing. Beside `Available` they say what its server does | the panel **Rescue system**, where the server was moved there before |
| `in the rescue system, not ready`, `may be in the rescue system` | Nothing, beside `Available`: its server was left there and is not ready, or nobody knows which system runs | the panel **Rescue system** |

A host shows one of them, the first in this order that applies. Where its
server is ready in the rescue system and one of the three about the disks
applies, the words say both: `in the rescue system: decide about its
disks`.

`decide about its disks` and the words about the rescue system also stand
beside other phases than `Pending`: a host can be `Available` though
nobody decided about its disks
([which](hosts.md#what-happens-to-a-servers-disks)). The other words
stand beside `Pending` only. A `Missing` host says nothing of the rescue
system, as meshi does not look at its server.

### Search and filters

The bar above the table narrows the list. Everything combines.

- **Search** matches, ignoring case, part of the host's object name,
  the server's name or ID, its addresses, product, location, CPU model
  or description. Press `/` to jump into it (when no other field has the
  focus), Escape to clear it.
- **Account**, **Provider**, **Location**, **Phase**, **Power**,
  **Acquisition**, **Disks** and **Rescue system** each choose one value,
  or all. **Disks**
  goes by [what is on them](hosts.md#what-is-on-the-disks): `has data`,
  `cannot tell`, `old system only`, `looks empty` or `not looked at`,
  and `waits for a decision about its disks`. **Rescue system** goes by
  where the server is: `ready`, `moving`, `does not answer` or `not there,
  though it was or should be`. A server that nobody ever moved there, and
  whose account does not want it there, has none of them. `the move there
  failed` finds the hosts whose last move did not go through.
  **Provider** offers
  every provider meshi supports and any other its hosts have, by name
  (`Hetzner Cloud`, `Hetzner Robot`); the page's address keeps the
  account type (`provider=hetzner-robot`).
- The label selector takes a Kubernetes label selector, such as
  `role=worker,env!=dev` or `meshi.zhurko.de/arch=arm64`, and applies
  it when you press Enter or leave the field. The [system
  labels](concepts.md#labels) and your own labels both work. A
  selector the API cannot parse shows `The label selector is not
  valid`, with a button that clears it.

The filters in use show as chips below the bar; the cross on a chip
removes that filter, **Clear filters** removes them all. A list with
no matches says so, with **Clear filters**.

### Hosts that are to be made ready

Where an account wants [its servers in the rescue
system](accounts.md#servers-that-wait-in-the-rescue-system), a box above the
table says how many of its hosts are `Pending` because their servers do not
wait there: `12 hosts of robot-main are Pending: their servers do not wait in
the rescue system.` **Make them ready for an install…** lists these hosts,
selects them all and opens [the dialog that moves
them](#making-many-servers-ready). It restarts nothing before you confirm that
dialog. The box is there for people who may move servers, while one of these
servers can be moved. New servers that meshi moves there by itself are not counted: nobody
has to do anything for those. The account's card has the same line.

### The address of a view

The namespace, the filters, the order and the page are in the page's
address. A link opens the same view, and the browser's Back, or
**Hosts** on a host's page, returns to it.

| Parameter | Example | Notes |
|---|---|---|
| `namespace` | `namespace=default` | none: all namespaces |
| `q` | `q=ryzen` | the search |
| `account` | `account=robot-main` | one account |
| `provider` | `provider=hetzner-robot` | comma-separated for several |
| `location` | `location=fsn1-dc14,nbg1-dc3` | comma-separated for several |
| `phase` | `phase=Pending,Missing` | comma-separated for several |
| `power` | `power=off` | comma-separated for several |
| `acquisition` | `acquisition=waiting,ruledOut` | comma-separated for several: `waiting`, `inProgress`, `failed`, `ruledOut`, `acquired`, `overridden`, `grandfathered`, `notRequired` |
| `disks` | `disks=has-data,cannot-tell` | comma-separated for several: `has-data`, `cannot-tell`, `old-system`, `blank`, `not-looked`, and `decide` for the hosts that wait for a decision about their disks |
| `rescue` | `rescue=Ready` | comma-separated for several: `Ready`, `Moving`, `NoAnswer`, `NotThere`, and `MoveFailed` for those whose last move there failed |
| `selector` | `selector=role%3Dworker` | a label selector, URL-encoded |
| `sort` | `sort=-memory` | column IDs, `-` for descending, comma-separated: `account,-memory` |
| `page` | `page=2` | from 1; none for the first page |

The column IDs for `sort` are `name`, `phase`, `power`, `account`,
`provider`, `product`, `location`, `ipv4`, `ipv6`, `cpu`, `memory`,
`disks`, `price` and `lastSeen`.

Another filter, another order or another namespace starts again at the
first page. A page past the last shows the last one. The selects show
one value; a link with several (`phase=Available,Maintenance`) shows
them as one entry, `Phase: Available, Maintenance`, and providers by
name (`Provider: Hetzner Robot, Hetzner Cloud`). `/hosts` is the
same list as `/`, with the same parameters.

For example,
`/?namespace=default&provider=hetzner-robot&phase=Available&sort=-memory`
lists the available Robot hosts of `default`, the most memory first.

### Selecting hosts and bulk actions

![Three hosts selected: the bulk actions bar with maintenance, refresh, labels and the open power menu](images/ui-bulk-actions.png)

A row has a checkbox when you may change its host: with `hosts.update`
or `hosts.operate` in the host's namespace (`operator` or `admin`,
[roles](#roles-and-what-you-may-do)). The one in the header selects
those rows of this page; **Select all 120** in the bar selects every
such host that matches the filters, on all pages. The selection stays
while you sort and page, and starts afresh with other filters or
another namespace. **Clear selection** ends it.

The bar runs each action on every selected host:

| Action | What it does | Asks first |
|---|---|---|
| **Maintenance on**, **Maintenance off** | switches [maintenance](hosts.md#maintenance) | no; only where on takes a [new server](hosts.md#a-new-server-that-meshi-moves-there-by-itself) out of meshi's hands, which the dialog says |
| **Refresh** | the `refresh` operation | no |
| **Acquire** | the `acquire` operation ([acquisition](hosts.md#acquisition)) | no |
| **Make ready for an install…** | moves the servers [to the rescue system](#making-many-servers-ready), and leaves them there | a dialog with each server and what is on its disks; you type how many they are |
| **Withdraw moves…** | takes back the moves there that [wait for their turn](hosts.md#one-move-after-another). It is there when one of the hosts has such a move. meshi does not ask again for one that it asked for by itself, [after a restart](hosts.md#when-a-server-that-waits-restarts) or for a [new server](hosts.md#a-new-server-that-meshi-moves-there-by-itself), and the dialog says how many these are | yes, with the list of hosts |
| **Check again** | the `inspect` operation, on servers that wait in the rescue system or did: whether they are there. It is there when one of the hosts is such a one | no |
| **Leave alone…** | the `hold` operation: the hosts are [held](hosts.md#held-hosts-and-release) until each is released | a dialog with the list of hosts, and one reason for all if you like |
| **Labels → Add or set a label…** | sets one label to one value | a dialog with the key and value |
| **Labels → Remove a label…** | removes one label | a dialog with the key |
| **Power → Power on…**, **Power off…**, **Reboot…** | the power operations | yes, with the list of hosts |

![The confirmation before rebooting three hosts, listing them](images/ui-bulk-reboot.png)

- The label dialogs suggest the keys the selected hosts have. Keys
  under `meshi.zhurko.de/` are meshi's own and refused. A label set
  this way merges: other labels stay.
- The power dialogs list the hosts by title, with the object's name in
  brackets where it differs (the first eight, then `… and 12 more`), and
  say what the action does. Power off and reboot open with the focus on
  **Cancel**. When some of the hosts are claimed by a cluster, the
  dialog says so and offers **Force it**; without it, the API refuses
  power actions on those hosts. When somebody left some of the servers
  alone, the dialog says first who, when and why, also before it
  switches servers on. When some of them wait in the [rescue
  system](#a-server-that-waits-in-the-rescue-system), it says how many
  leave it.
- **Leave alone…** leaves out the hosts that are held already or claimed
  by a cluster, and the dialog says how many. It does not touch a hold
  that is there.
- Each host gets its own request. A message at the bottom right says how
  it went: `Reboot: 3 hosts`, or `Reboot: 1 of 3 failed` with the first
  failures and their reasons. The label dialogs and **Leave alone…**
  keep the failures in the dialog instead.
- An action runs only on the hosts whose namespace allows it: labels and
  maintenance need `hosts.update`; refresh, acquire, checking again and power
  `hosts.operate`; leaving alone, making ready and withdrawing a move both;
  and power on a claimed host, and withdrawing its move, also `hosts.force`. The others are left out, and the message says so: `2
  hosts skipped: no permission hosts.update in namespace team-b`.
- `power-off-hard`, `reset`, an `inspect` of servers that never were in the
  rescue system, and an `acquire-rescue` that starts the server from its disks
  again are not offered for several hosts at once; run them from a host's page.
  Neither is accepting hosts that are not acquired: each needs a reason
  of its own. Nor is
  releasing held hosts: decide that for each server on its page.

[Security](security.md#operations-blast-radius-and-safety-rails) has
the safety rails around operations.

### Making many servers ready

**Make ready for an install…** opens one dialog for all selected hosts ([what
it does](hosts.md#many-servers-at-once)). From top to bottom it has:

1. what happens to the servers;
2. **What may happen to their disks later, at an install**, with [four
   answers](hosts.md#saying-it-before-the-move), and **Others may use these
   servers without asking again**. The last three answers need
   `hosts.install`. Below it stands how many of the hosts stay `Pending` until
   somebody decides about their disks;
3. the servers, each with what the last look found and when that was, what the
   answer comes to for its disks, and how it restarts. What else there is to
   know of a server stands there in amber: that nobody has looked at it, that
   its last move failed, or that a decision about its disks does not hold any
   more. Of a server [whose data is to be kept](hosts.md#keep-on-waiting) it
   says whether an install can start there after the move, and that this one is
   not reset. **Show what is on each** opens the lists of partitions and volumes;
4. the hosts that stay as they are, each with the reason;
5. the boxes about the [reset](#a-server-that-does-not-shut-down) of servers
   that do not shut down;
6. how long it takes: the moves an hour of each account, how many moves are
   before these, and about when the last one starts. Where a longer sync
   interval gives more moves, a link leads to the account's settings;
7. a field for the number of servers, and **Make ready**.

The dialog scrolls as a whole, so the way to the button leads past the list.
With the keyboard, the arrow keys and Page Down scroll, and Tab goes from one
question to the next.

After that the dialog says for each server what happened to its request, and
where it is now, such as `Asked for: it waits for its turn, 2 moves are before
it.` or `On its way, step 3 of 7: shutting the server down.` **Stop here** ends
the asking. At the end there are **Withdraw the 9 that wait** and **Ask again
for the 3 that are left…**, where there are such servers. A request to which no
answer came is counted apart from those that were refused: look at that host
before you ask again. You can close it at
any time then: the hosts page says the same of each host. Filter by **Rescue
system**: `moving` to find them again.

## A host's page

![The page of nbg-app-01: the last operation, hardware from the Robot catalog, the panels about its acquisition and its disks, the server's facts with the price you set, maintenance, the description and the labels, and Set login… in the panel SSH inspection](images/ui-host.png)

A host's page is `/hosts/<namespace>/<name>`, at the host's object
name, such as `/hosts/default/robot-main-2345604`. Above it, **Hosts**
returns to the list as you left it (**Archive** to the archive, for an
archived host), followed by the host's namespace (with several) and its
title.

The header shows the host's title (the server's name, or the object's
name where that is empty), its phase with [what it waits
for](#the-words-beside-the-phase), power and the status the provider
reports (`provider: running`). Under the title: the host's object name
where it differs, the server's ID, the ISP and its product with the
ISP's mark (`Hetzner Robot`), the account (a link to the account's
hosts, or its name and `deleted` when the account is gone), product and
location. Below it is
[the next step](#servers-that-were-there-before) for a server that was
there before, the last operation, and on a [held host](#held-hosts) who
holds it. A server renamed at the ISP gets its new title at the next
sync; the page's address stays.

### Servers that were there before

meshi does not log in by itself to a server that [was there
before](concepts.md#servers-that-were-there-before) its account's
acquisition was turned on. A person looks at it, and then takes it or
leaves it alone. While the host waits for that, a box at the top of its
page says what comes next and has the buttons for it:

1. `This server was there before: look at it, then take it or leave it
   alone.` **Inspect** logs in once, with commands that only read. It is
   off while the server is off. Where meshi has nothing to log in with, or
   only a password that it sends to no server whose host key nobody has
   confirmed, **Enter login…** stands in its place and asks for [the
   server's own login](#a-servers-own-login).
2. `This server was there before, and has been looked at: take it or
   leave it alone.` **Acquire** takes it: meshi logs in once more and
   checks the hardware. Where the account wants its servers in the [rescue
   system](#a-server-that-waits-in-the-rescue-system), **Make ready for an
   install…** stands in its place and takes the server as well.

A server without an IPv4 address meshi cannot look at. There **Accept…**
is the button of both steps. It is not there where the account wants its
servers in the rescue system: such a server cannot wait there, and is left
alone.

**Leave alone…** is there in both steps. It opens the dialog of **⋮ →
Leave this server alone…** ([held hosts](#held-hosts)).

**Inspect** and **Acquire** need `hosts.operate`, **Enter login…** needs
`hosts.update`, and **Accept…** and **Leave alone…** need both. Everybody
else reads what the host waits for. Once somebody asked for an
acquisition, the box is gone, and the panel **Acquisition** says how it
went and what helps. After one that failed the box comes back when an
**Inspect** has gone through, or when somebody cancelled an acquisition
through the rescue system.

### Operations

With `hosts.operate` in the host's namespace, the buttons at the top
right ask meshi for an [operation](hosts.md#operations):

| Button | Shown | Asks first |
|---|---|---|
| **Refresh** | when the account's provider can describe servers | no |
| **Inspect** | when meshi has something to log in with: the account's inspection settings, or [the server's own login](#a-servers-own-login) | no |
| **Terminal** | with `hosts.shell`, while [terminals](#a-terminal-on-the-server) are on; grey, with the reason, where none can open | [what is missing](#a-terminal-on-the-server), in a new tab |
| **Power on** | when the host is not on | no; yes where the server [does not answer in the rescue system](#a-server-that-waits-in-the-rescue-system) |
| **Power off** | when the host is not off | yes |
| **Reboot** | always | yes |
| **⋮ → Leave this server alone…** | with `hosts.update` too, on a host that is neither [held](#held-hosts) nor claimed | a dialog with an optional reason |
| **⋮ → Power off (hard)…** | always | yes, and you type the host's object name |
| **⋮ → Reset…** | always | yes, and you type the host's object name |
| **⋮ → Acquire through rescue…** | with `hosts.update` too, on a host that is not claimed; off, with the reason, on a server [left alone](#held-hosts) and where the rescue system would not let meshi in | yes, and you type the host's object name |
| **⋮ → Install OS…** | with `hosts.install` too, on a host that is not claimed; off, with the reason, where the API would refuse the install | a dialog of up to three pages; the last one wants the host's object name typed ([installing a system](#installing-a-system)) |
| **⋮ → Open the account's settings…** | with `accounts.write` too, where one of the two items above is off because a Hetzner Cloud account does not trust a rescue system's first host key | no; it opens [the account's dialog](#editing-an-account) at that checkbox |

**Acquire** and **Accept…** are in the [Acquisition
panel](#the-panels).

![The confirmation of a reset: it says what a reset does and wants the host's name typed](images/ui-confirm-reset.png)

- The dialogs name the host by its title and say what the action does
  to which server: its ID, its account and, where it differs from the
  title, the host's object name. Those that switch off or reboot open
  with the focus on **Cancel**, so a stray Enter does not confirm them.
- A typed confirmation wants the host's object name, which is unique,
  not its title, which may not be: the dialog says `Type the host's
  object name robot-main-2345604 to confirm`. Its button stays off
  until the name is right.
- **Acquire through rescue…** acquires the host [through the ISP's
  rescue system](hosts.md#acquiring-through-the-rescue-system): whatever
  runs on the server stops, and it starts into that. meshi asks its system
  to shut down first. Under **Afterwards** you choose what comes then:
  **Start it from its disks again**, which is chosen as the dialog opens, or
  **Leave it in the rescue system, ready for an install** ([a server that
  waits](#a-server-that-waits-in-the-rescue-system)). The dialog says what
  happens to this server, step by step, also that the account's SSH key is
  registered at the ISP and that a rescue system someone else armed is
  left alone. A box asks about [a server that does not shut
  down](#a-server-that-does-not-shut-down).
  The item is not there on a claimed host. It is off, with the reason
  under it, on a missing one, when the provider has no rescue system meshi can
  start, when the account has no SSH key, when the server has no IPv4
  address, and when a Hetzner Cloud account has the checkbox **Trust a
  rescue system's first host key** off. The reason names the checkbox, and
  **Open the account's settings…** below leads to it. Without
  `accounts.write` in the namespace the reason says that an admin can
  turn it on.
- On a [claimed host](hosts.md#claimed-hosts) every power action asks,
  and offers **Force it**. Without `hosts.force` in the namespace the
  power buttons are off and say why, and so is the **⋮** menu, and
  **Cancel…** is not there. What the API refuses on such a host is not
  there either: leaving it alone, moving it to the rescue system, an
  install, a release, a decision about its disks, **Archive…** and
  **Delete from inventory**. Once the host is [to be given
  back](hosts.md#giving-a-claimed-host-back), **Power on**, **Reboot**, **Reset…** and
  **Start from its disks…** are not there, as they would start the cluster's system again,
  and neither is **Cancel…** for the give-back.
- On a [held host](#held-hosts) every power action asks, **Power on**
  too, and the dialog says first who left the server alone, when and why.
- Where the server waits in the [rescue
  system](#a-server-that-waits-in-the-rescue-system), the dialogs that
  switch it off or restart it say that it leaves that.
- The buttons are off while the host's last operation is pending or
  running (`An operation is running on this host`; where it is a move that
  has not begun, `A move to the rescue system waits for its turn: cancel it
  first`), and the power
  buttons when the account's provider cannot switch power. Hover over
  a button to see why, or what it does.
- When the API refuses a request, the dialog stays open with the
  reason; a request without a dialog shows the reason in a message.
  [Hosts](hosts.md#when-an-operation-is-refused) lists the reasons.

The last operation shows the action and its state, who asked and when,
how long it took and its message. An operation of several steps, which
an acquisition through the rescue system is, also shows where it is
(`step 3 of 7: shutting the server down`, or `cleaning up, 1 of 2: setting
the next start to the disks` while it cleans up) and its last progress line.
Hover over the step for the name that the [API](api.md) and the messages
have for it. The steps of **Acquire through rescue…** are:

| The page says | The step |
|---|---|
| checking that it can begin | `check` |
| setting the next start to the rescue system | `arm-rescue` |
| shutting the server down | `shut-down` |
| starting the rescue system | `enter-rescue` |
| reading the hardware and the disks | `collect` |
| setting the next start to the disks | `leave-rescue` |
| leaving the server in the rescue system | `stay` |
| bringing the server back to its disks | `boot-back` |

[Hosts](hosts.md#acquiring-through-the-rescue-system) says what each does.

| State | Means |
|---|---|
| `Pending` | asked for; meshi has not started it yet. A request shows as `Pending` at once, also one made in another tab, by another user or with kubectl. |
| `Running` | under way, with a spinner. The hosts table shows a spinner next to the host too. |
| `Succeeded` | done; the message says what was found or done. |
| `Failed` | did not go through; the message, in red, says why. |

Where the server refused the login of an **Inspect**, or meshi did not
send the account's password because nobody has confirmed the server's host
key, the ways to look at it all the same are below the message:

- the account's public key, with a button that copies it. Put the line
  into `/root/.ssh/authorized_keys` on the server (or the file of the user
  the account logs in as), then press **Inspect** again;
- **Enter login…** (with `hosts.update`), for a user and a password or key
  that the server takes ([a server's own login](#a-servers-own-login));
- **Look through the rescue system…** (with `hosts.operate` and
  `hosts.update`), the dialog of **Acquire through rescue…**, with the
  same choice of what comes afterwards. The server
  restarts, and whatever runs on it stops. A server that is in order is
  acquired by it.

They are not there for a server that has a login of its own, nor for one
that meshi installed.

**Cancel…** on the last operation cancels it, for those who may ask for
its action (`hosts.operate`, and `hosts.update` too for `set-rdns`,
`accept`, `acquire-rescue` and `hold`, `hosts.install` for `release`
and `install`; on a [claimed host](hosts.md#claimed-hosts) `hosts.force`
as well).
It is there for a request that waits (`Pending`), and for an operation
of several steps that runs and does not clean up. The dialog says what
happens: a waiting request is withdrawn and nothing happens at the
provider; an operation of several steps stops after its current step and
runs its cleanup, which cannot be cancelled. While a server is being shut
down, the dialog also says that the request to shut down cannot be taken
back, and what meshi does when the server goes off. A running operation of one
step has no **Cancel…**: it runs to its end. A refusal of the API shows
in the dialog ([cancelling an
operation](hosts.md#cancelling-an-operation)).

The page follows the operation as it runs, without a reload ([live
updates](#live-updates)). A refresh, an inspection or an acquisition
that finishes brings new provider details or hardware facts with it.

### A server that does not shut down

Before **Acquire through rescue…** starts the rescue system, meshi [has the
server's own system shut
down](hosts.md#the-old-system-shuts-down-first), and does not cut off one that
runs on. The dialog has a box for that, which is off when the dialog opens:

> **Reset it if it does not shut down within 5 minutes. What it has not
> written yet is lost.**
> Without this, a server that is still on after 15 minutes runs on, and the
> operation fails.

| The server | The box |
|---|---|
| runs, as far as the ISP says | you may tick it |
| is off, or runs the rescue system already | is not there: nothing is shut down |
| has a decision that everything on its disks may be erased | is not there: meshi resets the server after 5 minutes without it, and the dialog says so |
| waited in the rescue system, and does not answer there | you may tick it: its own system may run again |
| may be in the rescue system, as nobody knows which system runs | you may tick it: meshi takes it for the server's own system, and the dialog says so |
| had empty disks at the last look, and no install began since | you may tick it. The dialog says when that look was, and that meshi resets the server at once, without a shutdown, if nothing answers there now |
| does not say whether it is on, as some Robot servers | **Reset it without a shutdown. What it has not written yet is lost.** You have to tick it, as meshi cannot see whether the server shuts down. The dialog says so, and its button stays off until then. **Refresh** asks the ISP again |

For a server that did not go off, the last operation says below its message
what holds and what to do:

| It says | What to do |
|---|---|
| `The server did not shut down, and runs on.` | Log in and shut it down yourself, then try again. Or try again, and tick the box. |
| `The server shut down too late. Its own system runs again.` | The same. |
| `The server shut down too late. meshi started it from its disks, and it does not answer yet.` | Look at it at the ISP if it stays silent. |
| `The server is off.` | Try again: there is nothing to shut down now. Or switch it on: once the ISP says that it is on, this is gone. |
| `Nobody knows whether the server is off.` | Look at it at the ISP, and switch it on there if it is off. |
| `The server was not asked to shut down, and runs on.` | The ISP did not say whether it is on. Stop what writes on it, then try again, and tick the box. |

**Try again…** opens the dialog again; it needs `hosts.operate` and
`hosts.update`. A link leads to [what else there is to
know](troubleshooting.md#a-server-that-does-not-shut-down).

After the 15 minutes the operation goes on for up to 15 more: meshi watches the
server, and starts it again when it goes off after all. The page asks you not
to shut it down in that time.

### Installing a system

**⋮ → Install OS…** installs an operating system on the server
([installing from the UI](hosts.md#installing-a-system-from-the-ui)).
It needs `hosts.operate` and `hosts.install` in the host's namespace.
The item is not there on a claimed host. It is off, with the reason under
it, while an operation runs, on a missing host, on a server somebody left alone, where
the host's details are not read yet or it is not acquired, where the
provider has no rescue system meshi can start, on a paused account,
where the account has no SSH key, where a Hetzner Cloud account has
the checkbox **Trust a rescue system's first host key** off, and where the
server has no IPv4 address. For the checkbox, **Open the account's
settings…** below leads to it. A server with data that nobody decided
about is not a reason: the dialog asks.

The dialog asks about the disks first, then about the system, and
shows what happens on its last page:

1. **The disks.** Where nobody decided, the dialog shows the choice of
   the panel **What happens to its disks**, without *Leave this server
   alone*; **Next** saves the decision. Where somebody decided, it shows
   the decision, what is gone and what stays, with **Change…**; **Next**
   takes it as it is. Where the disks look empty, it says `Its disks
   look empty.` and that meshi checks once more in the rescue system,
   with **Decide anyway**. Where nobody has looked at the disks, it
   says so and offers **Decide without looking…**, the panel's choice
   of what may be on them. A decision that a later look no longer
   matches, or one older than 30 days, is not taken: the dialog says
   why and shows the choice again.
2. **The system.** The profiles meshi offers come first, then the
   other published ones and your own, as on the [OS profiles](#os-profiles)
   page. A profile meshi cannot install is off, with the reason; so is,
   where the decision keeps the data, one whose system cannot take the
   old one's place. **Host name of the new system** starts as the server's name where that is
   a host name: letters `a-z`, digits and `-` between the dots, at most
   253 characters.
   Talos needs one thing more, its **Machine configuration**: the file for
   this machine, as `talosctl gen config` writes one for each kind of machine.
   Paste it, or take it with **Choose a file…**. **Next** has meshi check it
   first, which starts nothing, and what is wrong stands at its field. Where
   meshi doubts that the server keeps its address with the network in the
   file, it says why, and a checkbox appears below: **The network in this
   file is right as it is**. Tick it if you know that it is. The file holds
   the secrets of its cluster: the browser has it only while the dialog is
   open, so **Install again…** asks for it again, and meshi deletes it when
   the installation ends.
3. **The last page**, such as `Install Debian 13 on ax41-05`. It shows
   what is gone and what stays, and then **What happens now**: meshi
   looks at the disks again; the server restarts into a rescue system,
   and what runs on it stops; there the disks are checked once more,
   and if anything else would be lost, nothing is written and the old
   system starts again; the system is installed, and the server starts
   it. For disks that look empty, the third step says that if they are
   not empty after all, nothing is written and the server starts as
   before. For a decision taken without a look, what is gone says what
   the decision allows, as nobody saw the disks (`whatever is on its
   disks: nobody looked at them`); where it allows anything, the third
   step says that nothing on the disks stops the install. Afterwards
   the server is held until someone releases it.
   meshi registers the account's key at the ISP if it is not there, and
   replaces a rescue system someone else armed. Unless the disks look
   empty, it adds `Stop your databases first: the restart ends them,
   ready or not.` Where the decision [keeps the
   data](hosts.md#keeping-the-data), it says that the server is shut
   down first, and not reset when it hangs; that what the installer says
   it would write is checked too; that the system goes in the old root's
   place, and what stays is mounted where it was; and `Keeping data is
   no backup.` What is different for a server that waits in the rescue
   system is [below](#a-server-that-waits-in-the-rescue-system).
   Of Talos it says that it goes on one disk, and what the file makes of the
   server: `as a worker of the cluster "example" at
   https://203.0.113.10:6443`. Where the whole server is erased and has more
   disks, it adds `Its other disks are erased.` Where the file gives Talos
   volumes of its own, it says that Talos may take space on the other disks
   when it starts, also on one that stays.

The last page wants the host's object name typed (`Type
robot-main-2345678 to confirm`), also for empty disks. Its button says
what is erased: **Erase 2 disks and install** with the number of disks
the decision erases, **Replace the system, keep the data**, **Erase the
disks and install** for a decision taken without a look that allows an
old system or anything, and **Install** where the disks look empty or a decision taken without a
look allows blank disks only. A Hetzner Cloud Volume is erased only
where the decision names it. **Back** goes to the system, and clears
the typed name. When the decision or the disks changed
while the dialog was open, a yellow box says so (`anna decided
something else meanwhile.`), with **Look again**, and the button stays
off. When the API refuses the install (somebody decided something else,
the decision was taken back, the server was left alone meanwhile), the
dialog stays open with the API's sentence and **Look again**, which
goes back to the disks. Names that come from the server, such as a
system on the disks, stand in quotes.

While the install runs, the last operation shows where it is, in six
groups: *looked again*, *rescue system*, *checking the disks*,
*installing*, *starting* and *looking after*. A line before
*installing* says `from here on the disks are written`. Before the
line the strip says `Nothing has been written yet.`, and **Cancel: the
old system starts again…** stops it: meshi cleans up, the server starts
its old system again, and the decision about the disks stays. A server
that was in the rescue system before stays in one, and **Cancel…** says so.
After the line it says `Writing since 20:41.` (UTC), and **Cancel…** says `The
disks are half-written: the server stays in the rescue system until you
install again or release it.` Of an install that keeps the data it says
that the new system may be half-written, and that what was to stay is
not touched. On a host that a cluster claimed it says that the cluster installs
again, or that someone releases the host once the claim is gone. After an install that wrote and failed,
the next one says before the line `This install has written nothing
yet, but an earlier one wrote to the disks.`, and its **Cancel…** that
the server stays in the rescue system: there is no old system to go
back to. Of an install that keeps the data it says, up to the restart,
that the server stays as it is, and may stay shut down. Its last page says so in the third step too.

When the install ended, the strip says how, with the operation's
message, and offers the next step:

| How it ended | The strip says | Next step |
|---|---|---|
| Nothing was written: the disks were not as decided, something failed before the installer wrote, or the installer stopped before it wrote | `Not installed.` | **Look at it and decide again** where the disks changed, else **Install again…**; after an earlier install that may have half-written the disks, with its system filled in |
| Writing had begun, and failed: the server waits in the rescue system | `Failed while writing.` | **Install again…**, with the same decision and system filled in; or **Release…** of the held host. **Look at it and decide again** where the data was to be kept and [no install with that decision gets further](hosts.md#when-it-fails-while-writing) |
| The data was to be kept, the installer was done, and the new system did not answer | `Written, but meshi did not see the new system run.` | **Look at it and decide again**, or **Release…** where it runs ([written, but not seen](hosts.md#when-it-fails-while-writing)) |
| Talos is written completely, and meshi did not see it run | the same | Look at it with `talosctl`. Then **Release…** where it runs, or **Install again…**, with the same decision, profile and host name filled in |
| The new system is installed, and the server started the old one | `Installed, but the old system started.` | **How to change the start order** ([troubleshooting](troubleshooting.md#the-old-system-started-again)), **Release…** |
| Installed, and something that was to stay is not mounted or not there | `Installed, but not everything that was to stay is there.`, and what is missing | **Release…** |
| Installed | `Debian 13 is installed.`, and for a decision that kept something, `Everything that was to stay is there.` Of Talos it says that nobody could look, as it has no SSH | **Release…** |

The strip tells a failure while writing by the message, which then says
that the disks, or the new system alone, may be half-written. The
buttons need `hosts.operate`
and `hosts.install`; everybody else reads the end and its message.
**Install again…** and **Look at it and decide again** are off, with
the reason beside them, where the menu item would be off. The strip's
**Release…** is the one of the [held host](#held-hosts).

### Held hosts

**⋮ → Leave this server alone…** is for a server that is in use: nothing
is installed on it, whatever else is asked, until somebody releases it
([held hosts](hosts.md#held-hosts-and-release)). The dialog asks **Why
(optional)**, at most 256 bytes that everybody who sees the host reads,
and **Leave it alone** does it. You type no name: nothing is lost by it.

Below the header, a held host's page then says who holds it and since
when (`bob, 17 Dec: it is in use`, or `held after an install` for a
server an install holds), the reason they gave, and what a hold means:
a host an install holds can be installed again. Next to it, those with `hosts.operate` and `hosts.install` have
**Release…**. Its dialog says whose hold it ends and why that person left
the server alone, what the host is afterwards (`Available`: a cluster may
claim it; or `Maintenance`, `Pending` or `Missing`, and why), and that
the server is not touched and its disks are kept as they are. It asks
what happens to them: *Whoever uses it next decides what happens to
them*, or *They may be erased, by others too, without asking again*,
which needs a look at the disks, and the host's name typed where there
is data or something nobody can tell; the button then says **Release,
and they may be erased**. That answer is off while a decision [keeps the
server's data](hosts.md#keeping-the-data). **Release** ends the hold.
Everybody else reads that releasing needs the permission
`hosts.install`.

### A server that waits in the rescue system

A server can wait in the ISP's rescue system until somebody installs on
it, with nothing of its own running ([what that
means](hosts.md#a-server-that-waits-in-the-rescue-system)). To move one
there, choose **⋮ → Acquire through rescue…** and, under **Afterwards**,
**Leave it in the rescue system, ready for an install**. **Make ready for
an install…** opens the same dialog with that chosen: it is in the panel
**Rescue system**, which also a host has whose server never was there, where
its account wants it there. The dialog says what that means:

- Its own system does not run then.
- Whoever has the account's key gets in as root; password logins are off.
- A server at Hetzner Cloud costs the same as a running one.

It also says what the last look found on the disks, with a list under **What is
on them**, and asks **What may happen to its disks later, at an install**: [the
four answers](hosts.md#saying-it-before-the-move). With another one than **Ask
me after the look in the rescue system** it shows what is gone and what stays,
saves that decision first, and then asks for the move. You type the host's
object name once for both. When what it shows changes meanwhile, as somebody
looked at the disks again, the name has to be typed again.

From then on the host's page has a panel **Rescue system**, below the
hardware. It says how the server stands:

| Badge | The panel says |
|---|---|
| `ready` | since when it is ready for an install, and who asked for it; that an install starts from there, without a restart before it; that whoever has the account's key gets in; and that it starts from its disks after a restart. Where meshi moves it back then, the panel says so, with how often it did today; also where it does not, as the account is paused, its data is to be kept, it did so 3 times, or it does not know the server's own system |
| `lets the old key in` | the same server after the account got [another key](accounts.md#another-key-while-servers-wait), until meshi's next look: the old key gets in, and the new one does not. **Make ready again…** stands in the place of **Install OS…** |
| `does not answer` | what may be the reason, and since when. meshi goes on checking, and says `ready` again once the server answers |
| `moving` | that it is on its way there, since when and who asked for it; or that the move waits for its turn, how many of the account are before it, and [what for](hosts.md#one-move-after-another): `it is next: 1 move an hour, as Robot allows 200 requests an hour ...; the next starts at 14:05 UTC at the earliest`. **Cancel…** in the line of the last operation withdraws one that waits |
| `not there` | how it left the rescue system, such as `it restarted: its own system runs again` or `anna reset it: it starts from its disks`, and when; or why it is not ready there; or that nobody knows which system runs, and what to do; or that nobody moved it there yet, or that the last move did not go through |

Where the account wants its servers there and the host is `Pending` for
that, the panel says so: `The host is Available only while its server waits
there: its account says so.`

A server that restarted while it waited there is [moved back by
meshi](hosts.md#when-a-server-that-waits-restarts). The panel says so, with the time
at which meshi saw it: `It restarted around 12 Dec 03:10, and its old system runs again.
meshi moves it back: 2 moves are before it (1 of 3 today).` The words beside the phase
are `restarted, waits to be moved back: 2 moves are before it`, and in the line of the
last operation stands `requested by meshi, as the server restarted while it waited`.
While the move waits for its turn there are two buttons:

- **Move it now** asks for the same move in your name. It goes before those that meshi
  asked for, and behind those of other people. There is no name to type: the server is
  about to be moved anyway.
- **Leave alone…** opens the [dialog for that](#held-hosts): the move is
  dropped, and the old system runs on.

**Cancel…** in the line of the last operation has the old system run on, too, also once
the move has begun. For all three you need `hosts.update` beside `hosts.operate`.
Where meshi does not move a server back, the panel has the reason in place of all this,
such as `it restarted: its own system runs again; meshi does not move it back: its host
was in maintenance`, and **Make ready for an install…**. meshi does not try again when
the reason is over, and the panel says that too. Where the reason is that the server's
data is to be kept, it can be installed as it is, and the panel says so.

For a minute or two after an inspection found the restart, meshi has not decided yet. The
words beside the phase are `restarted, not moved back yet`, the panel says that meshi
looks at the server, and **Leave alone…** is there already.

The dialogs of **Power on**, **Power off**, **Reboot**, **Reset…**, **Leave alone…**,
**Acquire through rescue…** and **Install OS…** say it where they end a move back: that
the action takes the place of the one that waits, that meshi does not move the server
back then where it has yet to decide, or not after a restart that you ask for.

A [new server](hosts.md#a-new-server-that-meshi-moves-there-by-itself) that meshi moves
there by itself has the panel too. At first it says `A new server: meshi moves it there by
itself.`, and what the server has to prove before that. Of one that is off it says `A new
server, but off.`: switch it on at the ISP. Once the move is asked for, it says
`A new server: meshi moves it there by itself: 2 moves are before it.`, that meshi never
resets it, and how to stop it. In the line of the last operation stands `requested by meshi,
as the server is a new one`, and in the panel **What happens to its disks** `Decided by the
account's rule for new servers`. There are two buttons, until the move begins:

- **Make ready for an install…** asks for the same move in your name, which goes before those
  that meshi asked for. You decide about its disks then.
- **Leave alone…** opens the [dialog for that](#held-hosts), and the fresh system runs on.

**Cancel…** in the line of the last operation has it run on, too, also once the move has
begun: `meshi does not try it again with this server then`. The dialogs of the power actions,
of **Install OS…**, of the reverse DNS, of the server's own login, of **Accept…** and of
**Archive…** say it where they take the server out of meshi's hands. So do the maintenance
switch and the panel about its disks. **Install OS…** also
asks you to decide about the disks yourself while the server is not in the rescue system: the
rule's decision [does not hold for an install](hosts.md#a-new-server-that-meshi-moves-there-by-itself)
there. Where meshi
leaves a new server to you, the panels **Rescue system** and **Acquisition** say why, such as
`a new server that meshi left to a person: there is more on its disks than a fresh system`,
and [the next step](#servers-that-were-there-before) is yours.

Where somebody decided to [keep the server's data](hosts.md#keep-on-waiting), the panel
and the dialog say before the move: `Its data is to be kept. It can be installed as it
is, without a move to the rescue system. After the move an install can start from the
rescue system, if the server shuts down for it. Where it is reset instead, it has to
start from its disks once more before the install.` Before the server is acquired or
accepted they say that it can be installed as it is only after that. Where the server
was in the rescue system before, they say `if meshi finds its old system by the host
key, and that shuts down for it` in place of `if the server shuts down for it`:
whatever else shuts down there may be another system. The dialog says so too where
nothing answers in the rescue system now, and adds that the install needs no move once
that answers again. Of a server that is off they say that no such install can start
there after the move. Where the server is there and an install cannot keep its data,
the panel says why, and what to do, in the words of the condition
[`DisksFree`](hosts.md#the-condition-disksfree), also while nothing answers there or
the server is not ready. So does the panel of the disks, below the decision; and where
nobody decided yet, beside the choice to keep the data.

While the server is `ready` or `does not answer`, the panel also says how its
old system ended: `Its old system was shut down cleanly: the server was off
before meshi started it there.`, or `Its old system was cut off while it ran. What
it had not written yet is lost.`, or `meshi does not know whether its old system
shut down or was cut off.` For disks that look empty the panel says none of
these.

meshi checks every 10 minutes while the server is `ready` or `does not
answer`. The panel also says when meshi last got in, to about half an
hour. It says so when meshi does not check: while the account is paused,
on a `Missing` or an archived host, and once the server is `not there`. One
that [may still let an older key
in](accounts.md#another-key-while-servers-wait) is looked at every 10
minutes all the same, without a login, until another system runs there. So is
one that only the account's key is missing for: it is `ready` again within 10
minutes once the account has the key again that the rescue system lets in.

The buttons of the panel:

- **Install OS…** opens the dialog of [installing a
  system](#installing-a-system). The install [starts from
  there](hosts.md#an-install-on-a-server-that-waits). While the button is
  off, the reason stands below the buttons. It is not there for a claimed host.
- **Make ready for an install…**, on a server that does not wait there,
  moves it there; **Make ready again…** where a rescue system may run on it
  that nobody made ready, or that lets only an older key in. The dialog says
  so where somebody is to decide about the server's disks as well before its
  host is `Available`, and lets you decide there. It is not there for a claimed or held host. While the
  account cannot do that, the button is off, and the reason stands below
  with the way to the account's settings.
- **Check again** has meshi log in now, as **Inspect** does. A server that
  is `not there` becomes `ready` when it is there after all, but not in a
  rescue system that nobody made ready: that takes **Make ready
  again…**. Where nothing answers, meshi asks the ISP whether the server is
  on, and the panel says when it is off.
- **Start from its disks…** resets the server, and its old system starts
  again. It asks first, and you type the host's object name. It is there
  as long as a rescue system runs on the server as far as meshi knows, or
  may run there, also where the panel says `not there`: after the account
  got another key, or after a move that failed. Where nobody knows which
  system runs, the dialog says so. Where the server's data is to be kept, it
  says that an install which does so can start once the old system runs and
  lets the account's key in. A server that was in use before a move
  that failed does not have it: use **Reset…** there.

**Check again** and **Start from its disks…** need `hosts.operate`, on a
claimed host the second one `hosts.force` too; **Make ready for an
install…** needs `hosts.update` too, and **Install OS…** `hosts.install`.
Everybody else reads how the server stands. All of them are off while an
operation runs, and while a move waits for its turn (`A move to the rescue
system waits for its turn: cancel it first`). An archived host has none.

What else is different while a server waits, is in a rescue system that is
not ready, or may be in one, as nobody knows which system it runs (the
dialogs say `may be in the rescue system` then):

- **Reboot**, **Reset…**, **Power off** and **Power off (hard)…** take it
  out of the rescue system, and their dialogs say so; **Reboot** and
  **Reset…** also what that means for an install. **Power on** asks
  first where the server does not answer, may be there, or is off as the
  ISP says: if it is off, it starts from its disks. **Reboot** and **Power
  off** only ask the system that runs. Until somebody saw what came of it,
  the panel says to check again. After a restart do that 5 minutes later: the
  rescue system may still answer before. The rest of this list does not hold
  any more then: you asked for the server's own system.
- **Acquire through rescue…** moves it into a fresh rescue system, and
  then back to its disks or not, as you choose. If that fails, or somebody
  cancels it, meshi does not start the server from its disks.
- An install that erases goes on in the rescue system where the server
  waits. Its last page says that meshi looks at the disks there, that the
  server is not restarted before ump's rescue system runs, and when it is
  restarted all the same: if nothing answers there for 2 minutes, if its own
  system runs again, or if the rescue system does not let meshi in. If a
  system runs there that nobody knows, the install ends and restarts nothing.
- Such an install starts no old system when it stops before it wrote: its
  dialogs say that the server stays in the rescue system. After that the
  panel says `not there` where it left the server in ump's rescue system:
  **Acquire through rescue…** has it wait again, and **Start from its
  disks…** starts it.
- An install that [keeps the data](hosts.md#keep-on-waiting) goes on there as
  well, if the old system shut down before the move. Its last page says that
  meshi also looks whether something uses the disks there; that it shuts the
  server's own system down first if that runs again; and that in every other case
  it ends, and restarts nothing. If the old system did not shut down, or nobody
  knows, the page says why the install cannot start there and what to do, in place
  of what happens now, and its button is off. On a server that only may be there the button works: the install
  asks the server, and ends before anything restarts if a rescue system runs.
- **Archive…**, **Delete from inventory** and the deletion of its account
  leave the server where it is, and nobody looks at it any more. Each says
  so before you confirm. **Archive…** and the deletion of the account also
  say which key still gets in.
- **Set login…** warns that the host key that the server shows now is the
  rescue system's. Enter the login once its own system runs again.

### A server's own login

A server that an ISP just handed over often has a user and a password,
and does not know the account's key. For such a server you give meshi
[a login of its own](hosts.md#a-server-with-a-login-of-its-own). Two
buttons open the dialog, both with `hosts.update`:

- **Enter login…** in the panel **Acquisition**, while the host waits to
  be acquired or its last acquisition failed. It is also in the [next
  step](#servers-that-were-there-before) of a server that meshi has no
  login for, and below an **Inspect** that [the server
  refused](#operations).
- **Set login…** in the panel **SSH inspection**; **Change login…** when
  the server has one.

![Login for old-web-01: the user root, the port 22, the password typed, the server's host key with its fingerprint that nobody has confirmed yet, and the button Trust this key and log in](images/ui-host-login.png)

Type the password and press the button at the bottom right. That is all
for a new server: the user `root` and the port `22` are filled in.

- **Log in with** offers the **Password**, a **Private key** (without a
  passphrase) and **The account's key**. The last one is for a server
  that only needs another user or port; it is off when the account has
  no SSH key.
- A password that must be changed at the first login does not work here:
  log in by hand and change it first.
- meshi never shows a password or key that is set. Every change needs it
  again.

A password goes only to a host key that somebody confirmed. So meshi
reads the server's key when the dialog opens, and again when you leave
the port's field with another port. It does not log in for that. The
button says what you agree to:

| The server's key | The dialog | The button |
|---|---|---|
| nobody confirmed it yet | shows its type and its fingerprint. Compare it, if you can see the server's key somewhere else, such as in its console | **Trust this key and log in** |
| the one meshi knows | says so | **Save and log in** |
| another one than meshi knows | shows both, and asks for the tick **The server was reinstalled or replaced: trust this key**. If nobody reinstalled the server, do not tick it: somebody may be in between | **Trust this key and log in**, off without the tick |
| could not be read | says why, and offers **Read again** | off for a password; **Save** for a key: the login is stored, and meshi does not log in now. A key that somebody confirmed for the login before stays |

The button stands below the key. On a low screen you scroll past the key
to get to it, and **Enter** in a field shows you a new key first, if it was
not on the screen yet. A press counts only for the key that was there when
it began.

The dialog closes when the login is stored. Then meshi logs in with it:
it acquires a host that is not acquired yet, and inspects any other. A
server that [was there before](#servers-that-were-there-before) it
inspects too, so that you see what is on it before you take it. If that
is refused, for example because the account is paused, a message
says so, and the login stays. Without `hosts.operate` the button ends in
**save**: the login is only stored, for the next time meshi logs in.

The account's SSH settings do not count for this server while it has a
login of its own. **Remove this login** in the dialog brings them back;
it asks once. meshi removes the login by itself when it installs a
system on the server or when you archive the host.

The buttons are off while an operation runs on the host, and on a
`Missing` host: its address may be another server's by now. The login that
a `Missing` host has can still be removed: **Remove login…** stands in
place of **Change login…** there, and asks once. An archived host has
neither button.

### A terminal on the server

A shell on the server, in a tab of its own. It is there where somebody [turned
terminals on](install.md#terminals-on-hosts), for people who signed in and whose
role in the host's namespace is `admin` (`hosts.shell`). [Security](security.md#the-terminal)
says what it takes, and what it is worth to somebody else.

![A terminal on shell-web-01: above the black area the server's name, root@192.0.2.71 and the port, when it ends, Extend to 1 hour and End, and the line that long work belongs in tmux; in it a shell with some output](images/ui-terminal.png)

Press **Terminal** next to **Inspect** on the host's page. The host's page
stays, and leaving it ends no shell. The button is grey, with the reason, where
no terminal can open now: an operation of several steps runs, an install did not
finish, the host has no IPv4 address, or meshi has nothing to log in with.

**What the new tab asks for** is only what is missing. Who proved their second
factor in the last 15 minutes, on a server whose login somebody has confirmed,
gets the shell at once. Else the page says where the terminal logs in, and asks:

- **The host key**, before the first terminal on a server, and again when its
  user, port or key is another one. Compare it with the server's, on a way that
  you trust, such as the ISP's console: the page has the command for it. Then tick
  **This is the server's key**. meshi opens no other login than the one you saw.
- **A code of your app.** People of a provider sign in there again instead. That
  ends the terminals that they have open in this browser, and brings them back to
  this page. Who has no second factor that meshi can check reads why, and what
  helps ([who that is](authentication.md#terminals-on-hosts)).
- **The host's object name**, each time, on a server that a cluster claimed.

Only the button opens a shell at once. When you load that page anew, or come to it by
its address or after a sign-in, it says where it logs in and waits for **Open**: so no
other site can send your browser there while you type.

The page also says what one should know of the server: that its login has
changed since the last terminal, that it has a login of its own, that somebody
left it alone, that it was off when meshi last looked, or that this is the rescue
system, which is gone at the next restart. Opened at once, these lines are above
the terminal, and you can hide them.

**The bar above the terminal** has the server's name (a link to its page), the
user, the address and the port, and when it ends. Nothing that the server sends
can change it, nor the title of the tab. **meshi never asks for a code or a
password inside the black area**: if something there looks like it, the server
wrote it.

- **End** ends the shell. So does closing the tab: the browser asks first, once you
  have pressed a key or clicked in it.
- **Extend to 1 hour** (or what your meshi allows): the terminal then ends an hour from
  now. It asks for a code when the last one is too old, below the bar. Where that takes
  another sign-in at a provider, which would end the terminal, the page says so instead.
- 2 minutes before a terminal ends because nobody pressed a key, and 5 minutes
  before its time is over, the page says so, and the tab's title begins with `(!)`.
  With meshi's defaults you would be signed out at the same time as the first one:
  the line says both, any key keeps both, and no dialog takes your keys away.
- When a key gets no answer for some 15 seconds, or meshi is silent for a minute, the
  page says that meshi does not answer, and that what you typed last may not have
  arrived. After a break of half a minute in the network the terminal goes on by itself,
  up to half a minute later. When the page reaches meshi and this connection stays silent
  for as long again (10 to 80 seconds), the page gives it up, and you can open another one.
- **A shell ends with its terminal**, and with it what runs there. Long work
  belongs in `tmux`: then you find it again.

**When it ends**, the text stays, and below it stands why: you ended it, the
server is gone, the time is over, an operation began on the server, the connection
broke. **Open again** opens another one, and asks only for what is missing by
then. Where none opened, the page says that too, with the button that helps:
**Set login…**, **Inspect** or **Try again**. [Troubleshooting](troubleshooting.md#no-terminal-opens)
has the rest. When you are signed out, by the idle limit too, the tab shows the sign-in,
and the text is gone.

#### Keys, copying and pasting

All keys go to the server, but those that the browser or the operating system
keep for themselves, such as Ctrl+W.

| | Linux and Windows | Mac |
|---|---|---|
| Copy what is selected | Ctrl+C. Without a selection Ctrl+C interrupts, as always | ⌘C |
| Paste | Ctrl+Shift+V | ⌘V |
| Interrupt | Ctrl+C | Ctrl+C |
| Select while a program on the server uses the mouse | with Shift | with Option |

- The menu of the right mouse button and, on Linux, the middle one paste too, and
  so does dropping a text there. A file goes nowhere.
- A paste loses its control characters. Of several lines, or of one that ends with
  a line end, the page shows you the text and asks, unless the shell says that it
  can tell a paste from typing: a shell that cannot runs each line at once. `bash`
  and `zsh` of the last years say so, `sh` and most programs that ask something do not.
- More than 1 MiB is not pasted: copy it to the server as a file. **End** stops a long
  paste, but for the 48 KiB at most that are on their way.
- **Tab** is the shell's. Whoever uses no mouse ends the shell with `exit`: then
  the page has the keys again. Shift+Tab goes back to the text then, and Page Up,
  Page Down, Home and End move through it. In Safari, Option+Tab goes to buttons and
  links; Tab does once you allow it in **Settings → Advanced**.
- A screen reader hears that the terminal opened, the warnings and why it ended.
  What stands in the terminal it does not read by itself.

**On a phone** a row of buttons below the terminal has the keys that a phone has
not: **Ctrl** (for the next key, and colored until then), **Esc**, **Tab**, **↑** and
**↓**. A finger on the terminal moves through what it showed; in `less` and the like
use the arrows. The page fits in above the keyboard, also across. It is good enough to
look at a log and to stop something; for more take a computer.

**What there is not:** files to copy, more than one person in a terminal, a shell
that goes on after the connection broke, and a record of what was typed.

#### The ssh command

The panel **SSH inspection** has the row **ssh command** for everybody who sees the
host, whether terminals are on or not: `ssh -p 2222 root@203.0.113.11`, with a button
to copy it. It runs on your own computer, with a key of your own on the server, and
gives nothing that the page does not show. Where a user is called something that a
shell would read as more than a name, the row has only the user, the address and the
port.

### The panels

- **Hardware**: where the facts come from (`source: catalog`,
  `source: provider API` or `source: SSH inspection`) and when they
  were collected; the CPU, cores, architecture and memory; the disks,
  with device, model, serial number, WWN and firmware revision after an
  inspection, and where a disk's health was checked, a badge (`ok`,
  `failed`, `unknown`) with what the check said; under **Machine**, what
  the firmware says of the machine after an inspection (the system's
  maker and model, its serial number and UUID, the board, the BIOS's
  maker, version and date), whether it booted by `UEFI` or `BIOS`, and
  a **BMC** row once the BMC was looked for (`IPMI` with its address
  and MAC, `none` or `unknown`); the network interfaces with MAC
  address and speed; and the provider's own description of the
  hardware, where it gives one. Facts that are not known are left out.
  A host without facts says `No hardware facts yet` and what reads
  them. [Hosts](hosts.md#hardware-facts) explains the sources.
- **Acquisition**: where the host's [acquisition](hosts.md#acquisition)
  is, why, and what helps. Below it, how the last acquisition went,
  when, whether it went through the rescue system and who asked for it;
  whether the host was `Available` before the account's acquisition was
  turned on, and who accepted it and why; the memory and the disks the
  provider names next to those the server has; and the checks, each
  `passed`, `failed` or `not checked`, with what it found. On an account
  whose acquisition is off it says so. **Acquire** (with
  `hosts.operate`, where meshi has something to log in with) asks for an
  acquisition now; on a host that is `Available`, the panel says that
  one that finds something wrong takes the host out. **Enter login…**
  (with `hosts.update`), for a host that waits or failed, opens the
  dialog for [the server's own login](#a-servers-own-login). **Accept…** (with
  `hosts.operate` and `hosts.update`) is there for a host that waits,
  failed or is ruled out: the host then counts as acquired as it is. It
  asks for a **Note** that says why (at most 256 bytes), which the
  host's history and the audit log keep. Where the account wants its
  servers in the rescue system the dialog says that this does not make the
  host `Available`: its server has to be made ready there. For a server that
  [was there before](#servers-that-were-there-before) the panel
  says that meshi logs in only when somebody asks. While an acquisition runs, the
  panel says `Benihime is logged in over SSH, reads the hardware, checks
  the disks and looks at what is on them. This takes up to four
  minutes.`; for one through the rescue system it says that the server
  restarts into it, that it then starts from its disks or stays there, as
  it was asked for, and that this takes several minutes, and up to 15 more
  where its system is slow to shut down.
- **Rescue system**, on a host whose server was left in the ISP's rescue
  system, is moved there, or is wanted there by its account: [whether it
  waits there](#a-server-that-waits-in-the-rescue-system), and what you can do
  with it.
- **Disks of** the host's title:
  [what is on the server's disks](hosts.md#what-is-on-the-disks), as the
  last look saw it, with when that was and whether the server was
  running or in the rescue system. First one of the words `has data`,
  `cannot tell`, `old system only`, `looks empty` and `not looked at`, a
  sentence that says what is there, and how long the server had been up.
  Then a bar for each disk, with its kind, size and serial number, and
  small beside it the name the system gave it. The pieces of the bar are
  what lies on the disk, drawn to size; of a volume group's volumes each
  disk shows its share, as the group does not say where they lie. Under
  the bars is what could not be told (`Cannot tell: "data/vault" is
  encrypted and locked`). **Show everything that was found** opens a
  table: each partition, array and volume with the disks it is on, its
  file system, size, how much is used, where it is mounted and when it
  was last written. Screen readers get the table without opening it, and
  no bars. With more than 512 things or 64 disks the sentence says how
  many there are, and the panel shows none of them one by one.

  A look that is more than a week old says so. When the last look
  failed, the panel says why, and shows what the one before it found.
  **Look at the disks**, or **Look again** (with `hosts.operate`, where
  meshi has something to log in with), is the same as **Inspect**. Where a
  look failed, or nobody looked, **Look through the rescue system…**
  (with `hosts.update` too) opens the dialog of **Acquire through
  rescue…**: it restarts the server, so it asks for the host's name.
  Names of volumes, labels and places come from the server; the page
  shows them as text.
- **What happens to its disks**, for a host that is not claimed:
  [the decision about the disks](hosts.md#what-happens-to-a-servers-disks).
  Where nobody decided, it asks *What should happen to it?*: **Keep the
  data, replace the system**, **Choose disk by disk**, **Erase everything
  and start over** (with a line such as `All 3 disks. 7 things are lost,
  about 772 GB.`) or **Leave this server alone: it is in use**, which
  opens the dialog of **Leave this server alone…**. Where there is data
  or something nobody can tell, *Keep the data* is chosen when it is
  possible, else nothing; *Erase everything* is, for an old system only.
  For a server whose disks look empty it says `Nothing to decide: its disks
  look empty.`, with **Decide anyway**. Disk by disk, each disk has *New
  system*, *Leave as it is* and *Erase*; disks with data start at *Leave
  as it is*. Problems stand at the disk, and **Do that** makes the choice
  that solves them; a warning of an old system that stays has **Erase it
  too**. The provider's volumes are listed unticked (`a Hetzner volume,
  left alone unless you tick it`), USB and read-only disks without a
  choice. Two columns, **Gone** and **Stays**, say what the choice does,
  as the API answers 300 ms after the last change; a line with `!` is a
  folder with data on a system's own disk.

  *Keep the data, replace the system* ([keeping the
  data](hosts.md#keeping-the-data)) is grey while it is not possible,
  with ump's reason (`Not possible here: …`). It has a third column,
  **New**, and says under what stays where the new system has it, when
  it was last written, and what is `in use`. **Erase** beside a volume
  moves it to **Gone**, **Keep it** moves it back. A number leads to a
  note, such as why a volume stays locked. **Keep the old system's files
  too, in /old-root-DATE** formats no root, and says how much room it
  has. Where the server has two old systems, `Which system is replaced?`
  lists them. It frees no server for others, and a host whose data is
  kept is `Pending`, with `its data is to be kept` beside it, unless [its install
  can start in the rescue system](hosts.md#keep-on-waiting) and its account asks
  for no more.

  **Others may use this server
  without asking again** frees the server; where that loses something,
  the host's name is typed and the button says **They may be erased**,
  else it says **Save the decision**. Where nobody could look,
  **Decide without looking…** asks under which condition a server may
  be erased that nobody has seen; the third choice needs the name.

  A saved decision shows as `Decided: erase everything. anna, 17 Dec
  19:12. Until 16 January.`, what is gone and what stays, and `It
  starts nothing.`, with **Change…** and **Take back**. When a look since
  found something it does not cover, a yellow box says `Something
  changed since anna decided: …`, with **Look at it and decide again**.
  When somebody decided or looked meanwhile, saving is refused with who
  and what, and the panel shows what holds now. Deciding needs
  `hosts.install` and taking back `hosts.update`; everybody else sees
  everything, no buttons, and `Deciding needs the right to install.`
- **Provider details**: what the provider reports beyond the listing,
  in its sections (for a Robot server its contract, features and reset
  types), with when it was read.
- **Conditions**: type, status, reason, message and since when.
- **Server**: the addresses and server ID (each with a copy button),
  the server's name, account, provider (the ISP and its product), kind,
  product, location, architecture, price, the namespace (with
  several), and the cluster machine that claimed it, if any. While that host is [given
  back](hosts.md#giving-a-claimed-host-back), a line below says how far it is: `being erased,
  31 %`, or why it failed and when meshi tries again. Where the [machine is
  gone](hosts.md#claimed-hosts), a line there says that. The price
  has a badge: `yours` for one set by hand, with what the provider says
  under it, `from the ISP` for the provider's. The pencil next to it
  opens **The price of ...**: amount, currency and `month` or `hour`.
  The amount takes a point or a comma for the decimals and no
  thousands separator (`1200`, `39,90`). **Save** without a change
  keeps the provider's price the provider's. **Use the ISP's price**,
  or **Remove your price** where the provider states none, removes
  yours.

  Where the account's provider keeps reverse DNS (the `rdns`
  capability), each address has its reverse DNS name under it, `PTR
  mail.example.com`, or `PTR none`; `PTR not read yet: refresh the
  host` until meshi has read the host's entries (a host not refreshed
  since the upgrade that brought reverse DNS; an archived host shows
  only the names read before). The IPv6 prefix lists
  the addresses of it that have an entry, and **Other addresses** an
  additional address with one. With `hosts.operate` and `hosts.update`
  in the host's namespace, a pencil next to a name opens **Reverse DNS
  of ...**: type the name (a fully qualified host name, such as
  `mail.example.com`) and **Save**, or **Remove the entry**; **Add a
  reverse DNS entry** under the IPv6 prefix asks for an address of it
  too. Like the action buttons, both are off while an operation runs
  on the host. The change runs as the operation `set-rdns`, which the
  page follows as any other, and the name shows once it is done. On
  Hetzner Cloud, removing the entry of the IPv4 address gives it the
  ISP's default name again, so the dialog offers no removal of an
  IPv4 address that has the default name. Everyone else sees the names
  only ([reverse DNS](hosts.md#reverse-dns)).
- **Operations**: the **Maintenance** switch, which applies at once,
  and the **Description**, notes for the operators. Type and choose
  **Save description**, or **Cancel**.
- **Labels**: see [below](#labels).
- **SSH inspection**: when the host was last inspected or acquired, the
  fingerprint of its SSH host key, and the last error. While an
  inspection runs it says `Benihime is logged in over SSH, reads the
  hardware and looks at the disks. This takes up to two minutes.` For a
  server with a login of its own, the row **Login** says which one
  (`this server's own: root, port 22, password`). **Set login…** or
  **Change login…** (with `hosts.update`) opens the dialog for [the
  server's own login](#a-servers-own-login), also before anybody
  inspected the host; on a `Missing` host **Remove login…** is all that
  is left. The row **ssh command** is [for a terminal of your
  own](#the-ssh-command). On a server that meshi installed Talos on, the
  panel says `Talos has no SSH. Acquire through rescue… restarts the server
  and looks at it there.`, and has neither a host key nor an ssh command.
- **Timeline**: **Since**, the day the server came to you, when its
  server was first and last seen, and when its details were read.
  Since has a badge: `yours` for a date you set, `first seen` for the
  day meshi first saw the server (UTC). Its pencil opens a dialog with
  the date; **Use first seen** removes yours.
  [Hosts](hosts.md#your-price-and-your-date) has more on both.
- **Installs**, on a host with one: each install, newest first, with
  how it went (`installing`, `installed`, `failed`), the profile, the
  host name and the administrator of the new system, the versions of
  ump's rescue system and of the image, the data it kept (`5 volumes`,
  and the folder with the old system's files), who asked for it, and its
  message. After an install that went through, with `hosts.operate`
  and `hosts.update`, on an account whose provider keeps reverse DNS,
  and for a fully qualified host name: **Point 203.0.113.10's reverse
  DNS to web-01.example.com…** opens **Reverse DNS of ...** with that
  name filled in. It is not there when the entry has the name already. An
  install of Talos has a link too: **How to go on with talosctl**, to [ump's
  guide](https://ump.zhurko.de/docs/talos/).
- **History**: the host's life, newest first: when it was discovered,
  its phase changes, when it went missing and was listed again, the
  operations people asked for (who, and how they ended, a failure in
  red with its message), the systems installed (`Installed, asked by
  user:anna`), when its server came to wait in the rescue system and when
  it left that (`In the rescue system, asked by user:anna`, `Left the
  rescue system`, and how), who opened [a terminal](security.md#the-terminal)
  on it (`Terminal opened by user:anna`), and when it was archived and
  restored. Ten show; **Show all**
  shows up to 100.
- **Archive**: **Archive…** asks for an optional reason (at most 1024
  characters) and archives the host
  ([archiving a host](hosts.md#archiving-a-host)). When the ISP still
  lists the server and does not say it is cancelled, the dialog warns
  that the ISP may still bill it. For a host with a [login of its
  own](#a-servers-own-login) it says that the login is deleted, and that
  a restored host needs it again. Of a server that waits in the rescue
  system it says that it stays there. Off for a held host (the panel says
  who holds it; release it first) and while an operation is pending or
  running. A claimed host has no such panel.

  ![The History, Timeline and Archive panels of nbg-app-01: power off and on, archived and restored, a reboot and a refresh; Since, the date you set, with the badge yours; and Archive…](images/ui-history.png)

- **Remove from inventory**: **Delete from inventory**, after you type
  the host's object name. The server is not touched; if the account
  still lists it, the next sync brings the host back as `Pending`,
  without your labels and description. For a server that [was there
  before](#servers-that-were-there-before) the panel says that meshi
  forgets that too, and may log in to the new host by itself. Of a server
  that waits in the rescue system it says that it stays there. A claimed
  host has no such panel. A held one
  cannot be deleted, and neither can a host while an operation of
  several steps runs on it: the button is off and says why (cancel the
  operation and wait for its cleanup, or wait for it to end; while it
  cleans up, wait for the cleanup). To keep the record, archive the host
  instead. [Hosts](hosts.md#removing-a-host) has more.

![The page of the archived host staging-nbg-1: who archived it, when and why, that the ISP still lists the server, its price and date when it was archived, and Restore](images/ui-archived-host.png)

An archived host's page says at the top who archived it, when and why,
whether the ISP still lists the server, and its price and date when it
was archived, with **Restore**. It has no operations, no Archive panel,
and the maintenance switch is off; the price, the date, the
description and the labels can still be corrected. **Timeline** says
`Not listed since` when the listing lost the server. When its account
was deleted, the page says when the server was last listed and
**Restore** is off: add the account again first. Deleting an archived
host goes back to the archive.

Times such as `3 minutes ago` show the exact time when you hover over
them.

Maintenance, the description, the labels, the price and the date, the
server's own login, **Archive…** and **Restore** need `hosts.update` in the host's
namespace, and **Delete from inventory** `hosts.delete`; without `hosts.update`, the price and the date have no
pencil. With
none of them, the page shows `read-only` next to the host's title
(`You may not change hosts in namespace team-b`) and nothing to change.

### Labels

![The label editor with three changes: env removed, role changed to etcd, rack added](images/ui-labels.png)

The **Labels** panel lists meshi's own labels first (with a lock, the
key without its `meshi.zhurko.de/` prefix), which you cannot change.
Below are the host's other labels:

- Change a value in its field; the cross marks a label for removal
  (struck through, the arrow takes it back).
- Add a label with the **key** and **value** fields and **Add**. A new
  label shows in green until it is saved.
- The panel counts your changes; **Save labels** sends them, **Discard**
  drops them. Keys and values are checked as Kubernetes checks them
  before anything is sent.

Saving sends only what you changed. Labels that someone else changed
in the meantime show in the rows you did not touch and are not
overwritten. Labels every host of an account should have belong in the
account's host labels instead ([hosts](hosts.md#labels)).

## The archive

![The archive: legacy-web-01, still listed but cancelled, and staging-nbg-1, still listed, each with its ISP, dates, price, who archived it, the reason and Restore](images/ui-archive.png)

The archive (`/archive`) lists the archived hosts of the chosen
namespace: servers you gave up, kept with their record and history and
counted nowhere ([archiving a host](hosts.md#archiving-a-host)). Each
row has:

| Column | Shows |
|---|---|
| Host | the title, a link to the host's page, the object's name and the account; `deleted` next to an account that is gone |
| ISP | the ISP and its product |
| Came | the host's date when it was archived |
| Removed | when the ISP's listing lost the server, or `still listed (cancelled)` and `still listed` while the ISP lists it; `account deleted; last listed <date>` when its account is gone |
| Price | the price when it was archived |
| Archived | when, and by whom |
| Reason | the reason given |
| Namespace | with several namespaces |

**Restore** (with `hosts.update`) puts a host back into the hosts list
and the counts; it is off for a host whose account is gone. After a
restore the focus moves to the next **Restore**, or to the heading.
Viewers see the archive without it.

## Accounts

![The accounts page: cloud-main and robot-main synced, with the name that robot-main's key has at Hetzner Robot, and robot-lab not ready because the ISP refused its credentials (HTTP 401)](images/ui-accounts.png)

The accounts page (`/accounts`) has a card per account, in the chosen
namespace. A card shows:

- the ISP's mark, the name, the state, the ISP and its product
  (`Hetzner Robot`), the namespace (with several), and the
  description;
- the last sync's error, when there is one;
- **Hosts** (a link to the account's hosts; `3 not acquired` next to it
  leads to those its [acquisition](accounts.md#acquisition) keeps from
  being `Available`, counted as on the [summary
  cards](#summary-cards)), **Last sync**, **Interval** and **Last attempt**;
- **In the rescue system**: how many of the account's servers are `ready`,
  `moving`, `do not answer` or are `not there`, each a link to those hosts;
  where the account wants all of them there, also what keeps them from it,
  and how many are moved in an hour at most
  ([why](accounts.md#how-many-moves-an-hour)). Where meshi moves [new servers there by
  itself](accounts.md#new-servers-by-themselves), since when a server that comes is a new
  one: `meshi moves a new server there by itself: one that comes after 26 Dec 09:14.`; or
  that it has to list the same servers twice first, or that the account is paused. Such an
  account has `New servers: made ready by meshi` beside its other settings. In yellow, the servers that
  may still let [an old key](accounts.md#another-key-while-servers-wait) of
  the account in;
- the question [what `Available` is to mean](#the-hosts-page), while nobody
  has answered it;
- **Can**: the provider's capabilities, such as `describe` and `power`;
- **Labels**: the host labels the account puts on its hosts;
- the Secret with the credentials, and the SSH inspection settings:
  the user, the port, how meshi logs in (`key`, `password` or `key and
  password`) and whether it inspects by itself, whether the
  account's acquisition is on, whether its servers are to wait in the
  rescue system, and whether meshi moves new ones there by itself;
- with SSH inspection on, the [SSH key](#the-ssh-key), and its name at
  the ISP.

| State | Means |
|---|---|
| `Synced` | the last sync went through |
| `Sync failing` | the account is ready, but its last sync failed: the error is on the card |
| `Not ready` | meshi cannot use the account, for example because its Secret is missing or incomplete, or the ISP refused its credentials (HTTP 401): the card says why |
| `Paused` | no syncs, and no operation but leaving a server alone and releasing it starts until it is resumed; one of several steps that has started goes on |
| `Waiting for first sync` | new; the first sync has not run yet |

[Troubleshooting](troubleshooting.md#accounts) explains each failure.

The buttons at the bottom of a card, each where you hold its
permission in the account's namespace:

- **Sync now** lists the account's servers at once
  ([syncing now](accounts.md#syncing-now)); off while the account is
  paused.
- **Pause** and **Resume** ([pausing](accounts.md#pausing-an-account)).
  Resuming syncs at once.
- **Edit** opens the account's settings ([below](#editing-an-account)).
- **Delete** removes the account after you type its name. Its hosts go
  with it, and so do the Secrets meshi made for it; the servers at the
  provider are not touched. Its archived hosts stay in the archive, and
  the dialog says how many. Keys that meshi registered at the ISP stay
  there, and the dialog names them. It also names the servers that [wait in
  the rescue system](#a-server-that-waits-in-the-rescue-system): they stay
  there, and still let in the key that they were given. While one of its hosts is claimed by
  a cluster or held, or one of its hosts (archived ones too) has an
  operation of several steps under way, the API refuses, and the dialog
  shows the refusal with the host.

### The SSH key

A card with SSH inspection on shows the account's key, and so does the
account's edit dialog:

- the public half on one line, with a copy button that copies it in
  full, to put into the servers' `authorized_keys`;
- both fingerprints: `SHA256:...`, and the older MD5 form, as Robot's
  key management shows it;
- **made by meshi** for a key meshi made;
- where the key is at the ISP ([below](#the-key-at-the-isp));
- why meshi cannot use the key, when it cannot (the Secret is missing,
  the key has a passphrase; [troubleshooting](troubleshooting.md#the-account-shows-no-ssh-key-or-says-why-not));
- **reading the key…** while meshi has not read a key the account
  names yet, and for a moment after a change replaces a key meshi
  made: the card never goes back to a key meshi made before. After a
  key you gave is replaced, it may still show for a moment, until
  meshi has read the new one.

**New key…** (with `accounts.write`) makes a new key in the Secret
`<name>-ssh` after a confirmation. For an account without a key, or one
that names a Secret of your own, the button says **Let meshi make a
key…**; your Secret stays as it is. A Secret of your own named
`<name>-ssh` is the exception: meshi does not write it and answers
**New key…** with an error. The confirmation says what a new key
does to the servers: those that hold the old public key no longer let
meshi in by key, and meshi removes nothing from them. Add the new
public key to them ([a new key](accounts.md#a-new-key)). Where meshi
knows the old key at the ISP, the confirmation also says its name there:
it stays, and you remove it once nothing uses it. A server that you
ordered with the old key and that is not there yet will not let meshi
in: wait for it before you make a new key, or acquire it through the
rescue system later. While servers of the account are in the rescue system,
the confirmation names them: they [go on letting the old key
in](accounts.md#another-key-while-servers-wait) until they restart. There
is no way to see or download the private half.

### The key at the ISP

Below the fingerprints, the card and the edit dialog say what is known
of the key at the ISP: in Robot's key management, or among the Cloud
project's SSH keys. With **Register the key at Hetzner Robot** (or
**Hetzner Cloud**) on, each sync looks for it and registers it when it
is not there ([the key at the ISP](accounts.md#the-key-at-the-isp)):

| It says | Means |
|---|---|
| `At Hetzner Robot as meshi-default-robot-main-0fd0d53a` | the key is there under this name; the button beside it copies the name. Small text below, when there is any, says why the last sync could not look again |
| `The key is not registered at Hetzner Cloud:` and the reason, in an amber box | the ISP refused it, or never answered |
| `Registering the key at Hetzner Robot…` | a sync that is about to run does it |
| `meshi registers the key at Hetzner Robot once the account is resumed.` or `… once a sync goes through.` | no sync looks for the key while the account is paused or its syncs fail |
| `meshi does not register the key at Hetzner Robot by itself.` | the setting is off, as it is for accounts from before meshi had it, and for those from kubectl, git or the chart that do not turn it on. **Register it at Hetzner Robot** does |
| `Registered at Hetzner Robot as meshi-default-robot-main-0fd0d53a on Dec 12, 2026.` | the setting is off, and meshi registered the key earlier: while the setting was on, or when it started the rescue system. It does not look whether the key is still there; **Keep it there** turns the setting on |

A name that meshi gives ends with the first 8 digits of the key's MD5
fingerprint. Where it ends otherwise, the whole fingerprint stands
beside it, as two keys at Robot may have one name: `At Hetzner Robot as
meshi-default-robot-main (MD5 0f:d0:...)`.

After the name you read what happens to a server that you order with the
key:

| The account | A server you order with the key |
|---|---|
| has acquisition on | meshi logs in and acquires it by itself, once the ISP lists it and says that it is on ([what comes then](accounts.md#from-a-new-account-to-available-hosts)) |
| has meshi [take new servers](accounts.md#new-servers-by-themselves) | meshi restarts a new one with a fresh system into the rescue system by itself, and that system may be erased then. While the account's list of servers is still open, or its servers cannot wait there, a server waits for you |
| has acquisition off | meshi can log in to it, and it is `Available` without a check. **Edit account** opens the settings |
| logs in as another user than `root`, or on another port than 22 | the ISP puts the key on `root`, port 22: set [the login of that server](#a-servers-own-login) on its host's page |
| is paused | nothing until it is resumed |

The buttons **Register it at …** and **Keep it there** need
`accounts.write`. They ask nothing, change this one setting, and start a
sync; the name appears by itself.

### Adding an account

**Add account** opens a dialog in two steps. First, choose the type,
each with the ISP's mark and its product:

![Add an ISP account, step one: Hetzner Robot or Hetzner Cloud](images/ui-add-account.png)

Then **Next**, and fill in the account:

![Add a Hetzner Cloud account, step two: name, description, the API token, sync settings, SSH inspection with Register the key at Hetzner Cloud ticked, and acquisition](images/ui-add-account-details.png)

- **Name**: lower-case, at most 40 characters. Host names start with
  it (`cloud-lab-100001`).
- **Namespace**, with several namespaces only: the one chosen in the
  top bar, or the manager's default namespace when all are shown. It
  must be one where you hold `accounts.write`; the field says which
  those are. meshi refuses accounts in its own namespace while sign-in
  sessions are on. With one namespace, the account goes into the
  default one.
- **Description**: free text, optional.
- **Credentials**: **Enter them** (Robot: the web service user's login
  and password; Cloud: a project API token), and meshi keeps them in
  the Secret `<name>-credentials`, owned by the account. Or **Use an
  existing Secret** whose keys are the settings. The `url` setting is
  not offered here ([accounts](accounts.md#the-url-key)).
- **Sync interval**: such as `30m` or `1h`, at least `1m`; empty for
  the manager's default. **Start paused** keeps the account from
  syncing until you resume it.
- **Host labels**: labels put on every host of the account.
- **Inspect hardware over SSH**: on, with a key that meshi makes and
  registers at the ISP; see [inspection settings](#inspection-settings).
- **Acquire hosts before they are Available**: on, unless the manager
  says otherwise (`--acquisition-for-new-accounts`). The servers that the
  account has now stay as they are, and meshi does not log in to them by
  itself: look at each one, then [take it or leave it
  alone](#servers-that-were-there-before). meshi logs in to each server
  that comes later by itself, whatever **Inspect automatically** says,
  and makes it `Available` only once it passes the checks
  ([acquisition](accounts.md#acquisition)). Without inspection settings
  the hosts wait until someone accepts them, or enters [a
  login](#a-servers-own-login) for each, and the dialog says so.
- **Available means: waits in the rescue system, ready for an install**:
  on, unless the manager says otherwise (`--acquisition-for-new-accounts`). Each server is `Available` only once
  somebody moved it to the ISP's rescue system, and while it waits there ([what
  follows](accounts.md#servers-that-wait-in-the-rescue-system)). `It is moved back
  after a restart, at most 3 times a day.` Adding the account moves none, and
  restarts none. It takes acquisition with it, so **Acquire hosts before they are
  Available** is there only once you untick this one. In grey, off and with the reason,
  for an account without a key; nobody has answered for such an account, and the UI
  asks once it has hosts.
- **Take new servers with this key by itself**, below that box while it is ticked: on.
  meshi [restarts a new server into the rescue system by
  itself](accounts.md#new-servers-by-themselves) `when it has the account's key and nothing
  but a fresh system on its disks. That system may be erased then. Servers with data wait
  for you.` The servers that are there now are not new ones. Beside **Add account** stands
  `meshi will restart new servers with this key into the rescue system by itself.` as long as
  the box is ticked, and **Show the setting** leads to it. It is off, and in grey, for
  whoever does not hold `hosts.install` in the account's namespace.
- **Trust a rescue system's first host key**, on a Hetzner Cloud account
  with a key. meshi needs it to use the rescue system there
  ([why](accounts.md#a-rescue-systems-first-host-key)). It is on, and stays
  so, where the box about `Available` is ticked (`It goes with the first box.`),
  or where the password goes to new host keys. Else it is off.

**Add account** creates it. The account appears at once; its hosts
follow with the first sync. A setting the API refuses is marked at its
field; a name in use says so at **Name**. [ISP accounts](accounts.md)
says per provider which credentials to create and how.

### Editing an account

![Editing cloud-main with Rotate credentials ticked: the new API token is asked for](images/ui-edit-account.png)

**Edit** on a card changes the account's description, sync interval
and host labels (the list replaces the account's labels), and:

- **Rotate credentials**: for an account whose Secret meshi made, tick
  it and enter every setting anew (the fields start empty); **Save**
  replaces them in the Secret, keeps a `url` set there with kubectl, and
  starts a sync. When that Secret is gone, it makes it again. For a Secret of your own the box is off: change that
  Secret instead ([rotating
  credentials](accounts.md#rotating-credentials)). With acquisition on,
  the dialog says that meshi logs in by itself to servers that only the
  new credentials list; where it takes the account's new servers, that these are none.
- **SSH inspection**: **Keep**, **Change** or **Remove** the settings,
  or **Set up** for an account without them. The line above them says
  how the account logs in now (the key's Secret, and "a password" when
  one is set), and the [SSH key](#the-ssh-key) follows, with **New
  key…**. Removing deletes the key and password Secrets meshi made.
  Before you save a change that deletes or replaces a key meshi made
  (**No key (password only)**, a pasted key, an existing Secret, or
  **Remove**), the dialog says so: servers that hold it no longer let
  meshi in by key. It also names the servers that wait in the rescue system:
  they [go on letting the key in](accounts.md#another-key-while-servers-wait)
  that they were started with. For a key that you give it says `If that is
  another key than the new one`, as it cannot compare the two.
- **Acquire hosts before they are Available**: turned on, the hosts that
  are `Available` stay so and the others wait. meshi does not log in to
  the servers that are there by itself: a person [takes each one or leaves
  it alone](#servers-that-were-there-before). It acquires those that come
  later by itself. Turned off, the hosts that waited, failed or were
  ruled out become `Available` ([acquisition](accounts.md#acquisition)).
- **Available means: waits in the rescue system, ready for an install**:
  before you save, the dialog says what happens, such as `Nothing restarts
  now. A server that waits there already is moved back from now on when it
  restarts. 3 hosts that are Available become Pending until someone makes them
  ready.` Turned off, nothing restarts either: servers that wait stay in
  the rescue system, and meshi moves none back after a restart. It is in grey where the account cannot do it, with the
  reason: no key, or an ISP without a rescue system or power control.
- **Take new servers with this key by itself**, below it: as in the add dialog, and off for
  an account that is there until somebody ticks it. Turned on, it says from when on a server
  is a new one, and that meshi logs in by itself only to such ones then; turned off, that servers that wait in the rescue system stay there, and that
  every other new one is left to you.
- **Trust a rescue system's first host key**, on a Hetzner Cloud account
  with a key, as in the add dialog.

Only what you changed is sent.

The dialog has an address: `/accounts?edit=default/cloud-main` opens it
for an account, for those who may write it, once the page has read the
accounts: the form holds the settings as they are now. With
`&setting=rescue` it opens at the box **Available means: waits in the
rescue system, ready for an install**; the [question](#the-hosts-page)
leads there. With `&setting=new-host-key` it opens at **Trust a rescue
system's first host key**, where **⋮ → Open the account's settings…** on a
[host's page](#operations) leads. The checkbox has the focus and is not
ticked: read what stands beside it, tick it, and **Save**.
Closing the dialog takes both out of the address.

### Inspection settings

The SSH inspection part of both dialogs. The settings are for all
servers of the account. A server that needs another user, port, key or
password gets [a login of its own](#a-servers-own-login) on its page,
and meshi then uses that one.

- The key: **meshi makes a key** (the default for new settings: an
  account you add, or **Set up**; meshi makes an Ed25519 key in the
  Secret `<name>-ssh`, owned by the account, and shows its public half
  on the card), **Paste a private key** (without a passphrase; meshi
  keeps it in `<name>-ssh` too), **Use an existing Secret** (the key
  under `ssh-privatekey`), **No key (password only)** (when editing, it
  removes the key), or, when editing, **Keep the current key**. Saved
  settings get a new key from meshi with **New key…**, not here.
  The add dialog opens with the section on, **meshi makes a key**
  chosen and **Inspect automatically** off: meshi then inspects a host
  only when someone asks (with acquisition on, it still acquires each
  server that comes later).
- **Register the key at Hetzner Robot** (or **Hetzner Cloud**), with
  every choice but **No key (password only)**: meshi keeps the public
  half of the key at the ISP, so that you can choose it when you order a
  server ([the key at the ISP](#the-key-at-the-isp)). meshi puts it back
  when it is missing there: to have it gone, turn this off first, and
  then remove the key at the ISP. On Hetzner Cloud it needs a Read &
  Write token. The box is ticked when the account gets its first key,
  and shows what is saved for an account that has one.
- **SSH password**: optional, a second way to log in, or the only one
  with **No key (password only)** ([a password instead of a key, or as
  well](accounts.md#a-password-instead-of-a-key-or-as-well)). The field
  is write-only: meshi keeps the password in the Secret
  `<name>-ssh-password`, owned by the account, and never shows it
  again. Once saved, the dialog says **set** and offers **Keep the
  password**, **Replace it** (a field for the new one) and **Remove
  it**. **Replace it** writes only a password Secret meshi made: for a
  Secret of your own that the account names (made with kubectl), saving
  fails with `409`; change the password in that Secret instead. With a
  key as well, meshi tries the key first. The dialog refuses settings
  with neither a key nor a password.
- **Send the password to a new host key**, shown with a password, off
  by default: meshi then also sends the password to a server whose
  host key meshi has not recorded, trusting the first key it
  presents. The warning beside it says the risk: someone between meshi
  and the server at that first connection gets the password. A host
  key that a first login with the key recorded counts as known, so
  check it before you add a password to an account that has a key
  ([security](security.md#ssh-inspection)). On a Hetzner Cloud account
  it also allows what **Trust a rescue system's first host key** does,
  [below in the dialog](#editing-an-account). That one alone lets the
  password go nowhere.
- **User** (default `root`) and **Port** (default `22`).
- **Inspect automatically**: meshi inspects the account's hosts by
  itself, once each ([which ones](accounts.md#running-inspections)). Not
  the servers that were there when acquisition was turned on: somebody
  looks at them first. (An account whose acquisition was on before meshi
  told these servers apart has none that is marked.)

Authorize the public key on the servers you have first (the card shows
it for a key meshi makes), or let them take the password; [ISP
accounts](accounts.md#ssh-inspection) walks through it, and
[security](security.md#ssh-inspection) explains what the key and the
password can do.

## OS profiles

The page **OS profiles** (`/profiles`) lists what a server can become
when its system is installed ([OS profiles](profiles.md)). meshi lists
and checks profiles; **⋮ → Install OS…** on a host's page installs one
([installing a system](#installing-a-system)), and so does the API
([installing an operating system](hosts.md#installing-an-operating-system)).

**Published** shows what ump's storage publishes: the name, the system,
its family, the architectures and the description.

- The profiles meshi offers come first. The others are under **Other
  published profiles**, closed until you open it.
- Above the list: the storage, and when meshi read it. When the storage
  has no index, the page says that this is the built-in list. When it
  cannot be read, the page shows the error, and the list read before if
  there is one.
- A profile that meshi, or the ump in it, cannot use says why under its
  description.
- **View** shows the file as it is in the storage, with its comments.
  **New from this** starts a profile of your own from it.
- A profile of Talos says nothing of a cluster, and holds no secret of one:
  each install [asks for the machine configuration](#installing-a-system).

**Yours** shows your own profiles in the chosen namespace, each with
what ump says of it:

| Valid | Means |
|---|---|
| `checking…` | meshi has not checked what was saved last; the page looks again every 5 seconds |
| `valid` | ump takes the profile |
| `not valid` | ump does not; the message is below |
| `unknown` | the named entries could not be checked: ump's storage could not be read, or is newer than this meshi; the message is below. meshi tries again every minute |

**View** is there for everyone who may read the inventory. **Edit**,
**Delete** (after a question) and **New profile** need `accounts.write`
in the namespace.

### Writing a profile

**New profile** asks for a name and for what to **Start from**: a
published profile, the first one meshi offers unless you choose another,
or an empty one. The text is the published file with its comments, which
say what each field does; only its name is left out. Above the text
stands a short help with the fields that matter and a link to [ump's
description](https://ump.zhurko.de/docs/profiles/) of every field.

**Check** asks ump what it thinks of the text, and stores nothing: that
it takes the profile, or what is wrong, in ump's words. **Create
profile** (or **Save**) stores it. A text that is plainly wrong is
refused with the reason at its field. One that names an entry the
storage lacks, or that could not be checked because the storage does not
answer, is stored, and the list says so.

Choosing another start keeps a text you changed; **Replace it with ...**
takes the new one. Closing the dialog with a text you changed asks first.

## Administration

**Administration** (`/admin`) is in the top bar for a user-admin: a
person with the role `user-admin`, which holds `access.read` and
`access.manage` in all namespaces. It appears only with sign-in
sessions; the shared tokens never manage access. Its tabs are **Users**,
**Role bindings**, **Sessions**, **Identity providers**, **Roles** and
**Settings**. What the API checks behind each change is in
[authentication](authentication.md#rules-for-changing-access); every
change is in the audit log.

Whatever lets somebody in or gives a right asks for [your second
factor](#when-meshi-asks-for-your-second-factor-again) again when the last
one is not from the last 15 minutes.

Each change to a user asks for a **Reason** (3 to 500 characters, such
as a ticket number), which the audit log keeps with your name. A user-admin cannot reset, disable or delete
themselves, nor grant themselves a role, nor change a binding that
names them: another user-admin must (the item says `not yourself`).

### Users

![The users list: local users with their roles per namespace, whether two-factor authentication is on, the last sign-in and the state, and New local user](images/ui-admin-users.png)

`/admin/users` lists the local users and the people who signed in with
an identity provider that a binding lets in: how they sign in
(`Local`, or the provider), their roles per namespace and the bindings
they come from, two-factor authentication with the recovery codes
left (`At the provider` for provider users), the last sign-in and the
state. `you` marks your own user.

Above the list there are up to two lines, and most of the time none:

- `Two-factor for local users: off, …`, while it is off, with the place where
  it was turned off.
- `Only you can manage access. Add a second administrator (the role
  user-admin), or keep your recovery codes outside this computer.`, while that
  is so, and to you alone: without your phone and your codes nobody in the UI
  could let you in again
  ([a locked-out administrator](authentication.md#a-locked-out-administrator)).
  The role `admin` does not manage access, so it is not enough. When your
  recovery codes are used up, the line says to make new ones.
  It is not there where a binding gives the right to a group of a provider,
  or to somebody who has not signed in yet: meshi cannot tell then who else
  can.

| State | Means |
|---|---|
| `Active` | can sign in |
| `Password change pending` | has a temporary password and chooses a new one at the next sign-in |
| `Locked` | too many failed sign-ins; unlocks by itself after the lockout, or with **Unlock…** |
| `Inactive` | no sign-in for `users.inactiveAfter`; a user-admin reactivates it. The last person who can manage access never becomes inactive |
| `Disabled` | cannot sign in; its sessions ended |
| `No password` | made with kubectl, or its password went with [a lost key](install.md#when-the-key-is-lost) of the database; cannot sign in until its password is reset |

**New local user** asks for the **User name** (lower-case letters,
digits and `-`; the name to sign in with, it cannot change), a
**Display name** and an **Email** (a contact address, not
used to sign in). meshi makes a temporary password and shows it once,
with a copy button: hand it over by a safe way. The user chooses a new
password, and sets up two-factor authentication when it is required, at
the first sign-in. A new user has no access until a binding names them:
**Grant a role…** in the row's menu.

The menu **⋮** of a row:

| Item | What it does |
|---|---|
| **Grant a role…** | a new binding for this user ([below](#role-bindings)) |
| **Show sessions** | the user's sessions ([below](#sessions)) |
| **Reset password…** | a new temporary password, shown once; **Also reset two-factor authentication** for a lost authenticator. The user's sessions end. Local users only. |
| **Reset two-factor authentication…** | for a user who lost the app and the recovery codes: a new temporary password, shown once, and the user sets the app up again at the next sign-in; their sessions end. The old password alone would let anybody who knows it set up an app. Local users only. |
| **Unlock…**, **Reactivate…** | for a `Locked` or `Inactive` user |
| **Disable…**, **Enable…** | a disabled user cannot sign in, and every session of theirs ends at once; the user and their bindings stay |
| **Sign out everywhere…** | ends every session of the user; they can sign in again |
| **Delete…** | after you type the name. For a provider user, a binding that still matches them lets them in again at their next sign-in. |

[Resets](authentication.md#resets) and [user
states](authentication.md#user-states) have the details.

### Role bindings

![The role bindings: those from the configuration with a lock and read-only, and those made in meshi with Edit and delete, each with its role, namespaces, subjects and expiry](images/ui-admin-role-bindings.png)

`/admin/role-bindings` lists the bindings: name and description, role,
namespaces (with several, or where a binding names them), subjects,
where the binding comes from, and when it expires.

- **Source** `configuration`: from the Helm values or `auth.yaml`. The
  UI shows it read-only; change it there.
- **Source** `meshi`: made in the UI or through the API. **Edit** and
  the bin change and delete it, unless it names you.
- **Source** `kubectl`: made or last changed with kubectl, outside
  meshi's checks.
- `expired`: the expiry date has passed. The binding gives nothing; meshi
  does not delete it.
- **YAML** shows the binding as a `MeshiRoleBinding` manifest, to keep
  in git.

![New role binding: name, role, all namespaces or a list, the subjects with their kind and identity provider, a description and the expiry date](images/ui-admin-new-binding.png)

**New binding** (and **Grant a role…** on a user or a test sign-in)
opens the dialog:

- **Name**: the `MeshiRoleBinding`'s name; it cannot change.
- **Role**: `viewer`, `operator`, `admin` or `user-admin`, with what it
  allows.
- **Namespaces**: **All**, or **These** with their names. `user-admin`
  needs **All**. With one namespace the dialog leaves this out, and a
  new binding is for all namespaces, also those added later
  ([authentication](authentication.md#bindings-when-meshi-has-one-namespace)).
  It shows them still for a role you hold in some namespaces only, and
  starts with those.
- **Subjects**, with **Add subject**: a `User` (meshi's user name), a
  `Group`, an `Email` or a `Subject` of an identity provider. The
  dialog warns when the provider cannot match it: Google sends no
  groups, and Entra ID and GitHub emails do not count as verified.
- **Description**, for the people who review access.
- **Expires on**: from 00:00 UTC of this day the binding gives nothing.
  Empty: never.

Nothing changes until **Create binding**. meshi refuses a binding that
gives a permission you do not hold, or that names you.

### Sessions

![The sessions list: user, how they signed in, when, last activity, when each ends, address, and End](images/ui-admin-sessions.png)

`/admin/sessions` lists who is signed in: the user, how they signed in,
when, the last activity, when the session ends without activity and at
the latest, and the address. **User** filters it to one person (also
**Show sessions** on the users page). **End** asks first, then signs
the browser that holds the session out at its next request; the person
can sign in again, so to keep them out, disable the user. Your own
tab's session has no **End**: sign out instead.

### Identity providers

![The identity providers as cards: state, callback URL, restrictions, client secret expiry and last sign-in, each with Details and test sign-in](images/ui-admin-identity-providers.png)

`/admin/identity-providers` has a card per provider: its preset, the
state (`Ready`, or why not, such as a discovery document meshi cannot
read), the **Callback URL** to register at the provider (with a copy
button), the restrictions (`allowedGroups`, `allowedDomains` and
others), when the client secret expires, and the last sign-in.
Providers are defined in the Helm values or `auth.yaml`, never here.

**Details and test sign-in** opens a provider's page:

![The Keycloak provider's page after a test sign-in as carol: the person's subject, name, email, MFA claims and groups, every check, and the result The sign-in would be refused because no binding names her](images/ui-admin-test-sign-in.png)

**Test sign-in** opens the provider in a new tab. Sign in there as the
person to check; meshi runs every check, makes no user and no session,
and grants nothing. The result shows on the page for 15 minutes
(**Refresh** reads it again):

- `Every check passed: this person can sign in.`, `Every check passed,
  but no binding matches: the sign-in would end with no access.`, or
  `The sign-in would be refused.` with the reason;
- the subject, display name, user name, email and whether it is
  verified, the MFA claims (`amr`, `acr`) and the groups;
- each check and whether it passed, and what the matching bindings
  would give.

**Grant a role…** next to the subject, or a click on a group, fills in
a new binding for it. [Test sign-in](authentication.md#test-sign-in)
has more.

### Roles and Settings

`/admin/roles` lists the four roles with their permissions, what each
permission allows, and, with several namespaces, where each role
applies ([roles and permissions](authentication.md#roles-and-permissions)).

`/admin/settings` shows the sign-in settings; the UI only shows them,
they are changed in the Helm values or `auth.yaml`, or come with meshi
(`--sign-in`):

- **When a password or a session is stolen**: what stands against it.
  - **Two-factor for local users**: `required`, or `off` with the place:
    `--sign-in=password`, or `local.mfa.required: false` in `auth.yaml`. There
    is no button for it: who has taken over an administrator's session must
    not find one.
  - **A second factor counts for**: `sessions.codeValidFor`, how long meshi
    does not [ask again](#when-meshi-asks-for-your-second-factor-again).
  - A row for each way to sign in: whether it needs a second factor, or that
    this is GitHub's or Google's matter, which meshi cannot see; and whether
    meshi asks these people again before they change who may do what, or that
    an open session of theirs is enough for it. For a provider with
    `maxAuthAge` it says how old a sign-in there may be when the provider
    answers without asking.
  - **Terminals on hosts**: `off`, or `on` with how long one lasts and how long
    it stays open without a key ([what they
    are](#a-terminal-on-the-server)). While they
    are on, the rows above say who cannot let anybody in or give a right any
    more, as meshi [cannot ask them](authentication.md#terminals-on-hosts) for a
    second factor.
  - Where several meshis have a database on a PostgreSQL server together, that
    these are the settings of the one that has answered: each has its own flags
    and its own `auth.yaml`.
- **Below their floor**: the settings weaker than meshi's floor, with
  the value, the floor and its source ([settings below their
  floor](authentication.md#settings-below-their-floor)). meshi accepts
  them and logs a warning.
- **Local users**: the password length and rule.
- **Your session**: its idle limit and when it ends at the latest.

## Live updates

The UI follows the API's event stream ([`GET
/api/v1/events`](api.md#get-apiv1events)): changes appear as they
happen, whoever made them, in the UI, with kubectl or by meshi itself.
No reload is needed. The indicator in the top bar says how it goes:

| Indicator | Means |
|---|---|
| `Live` (green) | the stream is connected |
| `Connecting` (blue) | the stream is being opened |
| `Polling` (amber) | the stream is down: the lists are read again every 15 seconds while the UI reconnects, at first after a second, then less often, up to every 30 seconds |

When the stream is back, the UI reads the lists again, so nothing that
changed meanwhile is missed. While the stream is down and an operation
runs, a host's page reads the host every 2 seconds. A proxy that
buffers or cuts long requests keeps the UI on `Polling`;
[troubleshooting](troubleshooting.md#the-ui-does-not-update-live)
shows how to check.

The stream carries hosts and accounts, not OS profiles: their page reads
its lists again after you change one, while a check is awaited, and with
**Reload**.

The stream carries the changes of the namespaces you may read. meshi
caps the streams: 10 per session and 50 per shared token, so the
eleventh tab of one session stays on `Polling` and tries again after
30 seconds (`429 too_many_streams`, [events](api.md#get-apiv1events)).
The page of a [terminal](#a-terminal-on-the-server) takes no stream.

## Roles and what you may do

meshi has four roles ([roles and
permissions](authentication.md#roles-and-permissions)). A person holds
them per namespace, through role bindings; the shared tokens hold
`admin` or `viewer` in every namespace; with `--auth-mode none`
everyone is `admin`.

| | `viewer` | `operator` | `admin` | `user-admin` |
|---|---|---|---|---|
| Hosts page | search, filters, sorting; no checkboxes | selection and bulk actions | the same | no hosts (no inventory permission) |
| A host's page | everything shown, nothing to change | operations, acquiring and accepting, deciding about the disks, installing a system, leaving the server alone and releasing it, reverse DNS, the server's own login, maintenance, description, labels, price and date, archive and restore | also **Force it** and delete | none |
| Archive | the archived hosts | **Restore** | the same | none |
| Accounts | the cards, with when each account was created | **Sync now** | also add, pause, resume, edit, delete | no accounts |
| OS profiles | both lists, and every profile's text | the same | also **New profile**, edit, delete | none |
| Administration | no | no | no | everything |

A user-admin who also runs hosts holds a second binding, such as
`admin` in all namespaces.

![The accounts page as an operator in default and a viewer in team-b: Sync now on the accounts of default, no buttons on the account of team-b, and no Add account](images/ui-operator.png)

The UI shows each action only where you hold its permission, in the
namespace of the host or account:

- On the hosts page, only the rows you may change have a checkbox;
  **Select all 18** counts only those. A bulk action leaves out the
  hosts whose namespace does not allow it, and says so
  ([bulk actions](#selecting-hosts-and-bulk-actions)).
- With one namespace chosen where you may change nothing, the hosts
  and accounts pages show `read-only` next to their title (`You may not
  change hosts in namespace team-b`); a host's page shows it next to
  the host's title.
- On the accounts page, **Sync now** needs `accounts.sync`, and
  **Pause**, **Resume**, **Edit**, **Delete**, **New key…**, **Register
  it at …** and **Add account** need `accounts.write`. Everyone who may
  read the account sees its public key and the key's name at the ISP.
- On the OS profiles page, **New profile**, **New from this**, **Edit**
  and **Delete** need `accounts.write`.
- The **Namespace** list holds only the namespaces you may read. The
  page of a host in another namespace says `Host not found`, as if it
  did not exist.

![The page of a host as the viewer sees it: the read-only badges and no action buttons](images/ui-viewer.png)

A viewer sees `read-only` in the top bar and on a host's page. Viewers
still see the whole inventory of their namespaces, addresses and serial
numbers included. The API checks every request whatever the UI shows:
it refuses a change you may not make with `403` and the permission and
namespace ([errors](api.md#errors)).

## Themes

![A host's page in the dark theme, with an inspection running](images/ui-dark.png)

The UI has a light and a dark theme. The switch in the top bar cycles
through **system** (follow the operating system's setting), **light**
and **dark**; its icon shows the current choice. The choice is kept in
this browser. The sign-in page's picture side is always dark.

Phases keep their colors in both themes, and a status is always
written as well as colored. [Brand](brand.md#colors) has the palette
and the contrast ratios.

## Keyboard and screen readers

- **Skip to content** is the first stop of Tab on every page.
- `/` jumps into the hosts search; Escape clears it. Enter applies the
  label selector.
- In a table, the host's title is a link; Tab reaches it, the copy
  buttons, the checkboxes and the column headers, which sort. A row's
  checkbox is named after the title and, where it differs, the object
  name (`Select worker-07 (robot-main-2345678)`), so two hosts of one
  title stay apart.
- Menus (**Columns**, **Labels**, **Power**, **⋮**) open with Enter,
  Space or the down arrow; the arrow keys, Home and End move, Escape
  closes.
- Dialogs keep the focus inside and close with Escape, except while
  they save. Dialogs that switch off, reboot or delete open on
  **Cancel** or on the field to type the name into.
- Screen readers hear the hosts count and the selection count when
  they change, a host's operation state and message when they change
  (not the times that tick), and the messages at the bottom right
  (errors as alerts), and in the dialog for a server's own login the
  server's key once it is read. The live indicator is a status. Phase dots,
  icons and copy buttons have names, such as `Phase Available`, `In
  maintenance` and `Copy IPv4 address of worker-07
  (robot-main-2345678)`: a copy button in the table, like a row's
  checkbox, names the host by its title and object name.
- [A terminal](#a-terminal-on-the-server) has all keys, Tab too, until the shell
  ends; the end takes the focus, and **Open again** comes next.
- The pictures of Benihime are decoration (the text next to them says
  everything), except the sign-in scene, which has a description. So
  are the ISPs' marks: screen readers hear `Hetzner Robot`.
- The footer's links, which leave meshi, tell screen readers that they
  open in a new tab.
- With reduced motion asked for in the operating system, nothing
  moves.

## See also

- [Authentication](authentication.md): sign-in methods, roles and role
  bindings, sessions, local users, identity providers, runbooks.
- [Hosts](hosts.md): maintenance, labels, operations and hardware facts
  in depth, with kubectl and the API.
- [ISP accounts](accounts.md): credentials per provider, settings,
  rotating, SSH inspection.
- [OS profiles](profiles.md): the published ones, the storage, your own.
- [Security](security.md): tokens, sessions, roles, the proxy mode,
  the safety rails of operations.
- [REST API](api.md): what the UI calls.
- [Troubleshooting](troubleshooting.md#api-and-ui): when the UI does
  not sign in, refuses changes or does not update live.
- [Brand](brand.md): Benihime, the colors and the pictures.
