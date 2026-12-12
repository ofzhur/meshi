<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Web UI

meshi serves a web UI on the same port as its API: the inventory of
hosts, their pages, and the ISP accounts. The UI is a view of the same
`MeshiHost` and `MeshiAccount` objects that kubectl and the
[REST API](api.md) show: what you change in the UI, kubectl sees, and
the other way round. This page is a tour of it. How to reach the UI
(port-forward, Ingress, a proxy) is in [installation](install.md);
what the hosts and accounts are, in [concepts](concepts.md).

The examples use the accounts `robot-main` (`hetzner-robot`) and
`cloud-main` (`hetzner-cloud`) in the namespace `default`. The
screenshots show made-up servers.

## Signing in

![The sign-in page: Benihime at the console of the datacenter's mission control, and the API token form](images/ui-sign-in.png)

Paste a token into **API token** and choose **Sign in**. The UI checks
the token with the API and opens the hosts page. The chart creates one
token per role in the Secret `meshi-api-tokens`:

```console
$ kubectl -n meshi-system get secret meshi-api-tokens -o jsonpath='{.data.admin}' | base64 -d; echo
```

- The `admin` token may do everything; the `viewer` token may only
  look ([roles](#roles-admin-and-viewer)).
- The token is kept for this browser tab only (`sessionStorage`): it
  survives a reload and goes when the tab closes. A new tab asks again.
- **Sign out** (the arrow at the right of the top bar) forgets the
  token at once.
- For a token the API does not take, the form says `The API did not
  accept this token. Check that it is the admin or viewer token of
  this meshi.`
- When the token is rotated or its role turned off while the UI is
  open, the UI signs out and says `The API did not accept the token
  any more. Sign in again.`

While the UI asks the API who you are, it shows `Connecting to
meshi…`. When the API does not answer, or answers with an error, it
says `Cannot reach the meshi API` with the reason, and **Try again**.

With `--auth-mode none` (meshi behind a proxy that signs people in)
there is no sign-in page and no **Sign out**: everyone the proxy lets
through is `admin`. [Security](security.md#behind-an-authenticating-proxy)
explains when that is safe. [Troubleshooting](troubleshooting.md#the-ui-does-not-sign-in)
helps when signing in fails.

## The top bar

Every page has the same bar at the top:

- **Hosts** and **Accounts**, the two lists. The logo goes to the
  hosts too.
- **Namespace**: `All namespaces` or one of them. The list holds the
  manager's default namespace and every namespace that has accounts or
  hosts. The choice is in the page's address (`?namespace=default`)
  and stays as you move between pages; choosing another namespace on a
  host's page goes back to the hosts list.
- The live indicator: whether changes arrive as they happen
  ([live updates](#live-updates)).
- `read-only`, for a token that may not change anything, and the role,
  `admin` or `viewer`.
- The theme switch ([themes](#themes)), meshi's version, and **Sign
  out**.

## The hosts page

![The hosts page filtered to Hetzner Robot hosts that are Available, sorted by memory: summary cards, the filters with their chips, and the table](images/ui-hosts.png)

The hosts page (`/`) is the inventory: every server of the accounts in
the chosen namespace. The count at the top right says how many hosts
there are, or how many match the filters (`Matching: 7 hosts`).

### Summary cards

- **Hosts**: how many, how many are on, off or of unknown power, and a
  bar and a count per phase. The phases are buttons: choose one to
  filter the table by it, again to stop. Several can be on at once.
- **Capacity**: cores, threads, memory and disk of the hosts that are
  not `Missing`.
- **Monthly cost**: the hosts' prices added up per currency; hourly
  prices count 730 hours.
- **Accounts**: how many are ready, and how many fail. It links to the
  accounts page.

### The table

Each row is a host. The **Host** column shows the host's name, the
server's name at the provider and its ID, with a colored dot for the
phase, a wrench for a host in maintenance and a spinner while an
operation is pending or running. The other columns:

| Column | Shows |
|---|---|
| Phase | `Pending`, `Available`, `Maintenance`, `Claimed` or `Missing` |
| Power | `on`, `off` or `unknown` |
| Account, Provider | the host's account and its provider |
| Product, Location | from the provider's listing |
| IPv4, IPv6 | with a button that copies the address; IPv6 is hidden until you show it |
| CPU | the model, and the cores (`8 cores`, `8c / 16t` with threads, `4 vCPU (shared)` on a cloud server) |
| Memory, Disks | from the hardware facts; `—` until meshi knows them |
| Price | per month, or per hour where the provider bills by the hour |
| Last seen | when a listing last had the server |

- Choose a host's name, or anywhere in its row, to open its page.
- Choose a column's header to sort by it, again to reverse the order,
  a third time to stop. Hold Shift while you choose a header to sort
  by a second column too.
- **Columns** shows and hides columns; **Reset to default** brings the
  default set back. The choice is kept in this browser.
- Below the table: which rows you see (`1–50 of 120`), **Rows per
  page** (25, 50, 100 or 250; 50 at first, kept in this browser) and
  the arrows to the previous and next page.

### Search and filters

The bar above the table narrows the list. Everything combines.

- **Search** matches, ignoring case, part of the host's name, the
  server's name or ID, its addresses, product, location, CPU model or
  description. Press `/` to jump into it (when no other field has the
  focus), Escape to clear it.
- **Account**, **Provider**, **Location**, **Phase** and **Power**
  each choose one value, or all.
- The label selector takes a Kubernetes label selector, such as
  `role=worker,env!=dev` or `meshi.zhurko.de/arch=arm64`, and applies
  it when you press Enter or leave the field. The [system
  labels](concepts.md#labels) and your own labels both work. A
  selector the API cannot parse shows `The label selector is not
  valid`, with a button that clears it.

The filters in use show as chips below the bar; the cross on a chip
removes that filter, **Clear filters** removes them all. A list with
no matches says so, with **Clear filters**.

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
| `selector` | `selector=role%3Dworker` | a label selector, URL-encoded |
| `sort` | `sort=-memory` | column IDs, `-` for descending, comma-separated: `account,-memory` |
| `page` | `page=2` | from 1; none for the first page |

The column IDs for `sort` are `name`, `phase`, `power`, `account`,
`provider`, `product`, `location`, `ipv4`, `ipv6`, `cpu`, `memory`,
`disks`, `price` and `lastSeen`.

Another filter, another order or another namespace starts again at the
first page. A page past the last shows the last one. The selects show
one value; a link with several (`phase=Available,Maintenance`) shows
them as one entry, `Phase: Available, Maintenance`. `/hosts` is the
same list as `/`, with the same parameters.

For example,
`/?namespace=default&provider=hetzner-robot&phase=Available&sort=-memory`
lists the available Robot hosts of `default`, the most memory first.

### Selecting hosts and bulk actions

![Three hosts selected: the bulk actions bar with maintenance, refresh, labels and the open power menu](images/ui-bulk-actions.png)

With the `admin` role, each row has a checkbox. The one in the header
selects the rows of this page; **Select all 120** in the bar selects
every host that matches the filters, on all pages. The selection stays
while you sort and page, and starts afresh with other filters or
another namespace. **Clear selection** ends it.

The bar runs each action on every selected host:

| Action | What it does | Asks first |
|---|---|---|
| **Maintenance on**, **Maintenance off** | switches [maintenance](hosts.md#maintenance) | no |
| **Refresh** | the `refresh` operation | no |
| **Labels → Add or set a label…** | sets one label to one value | a dialog with the key and value |
| **Labels → Remove a label…** | removes one label | a dialog with the key |
| **Power → Power on…**, **Power off…**, **Reboot…** | the power operations | yes, with the list of hosts |

![The confirmation before rebooting three hosts, listing them](images/ui-bulk-reboot.png)

- The label dialogs suggest the keys the selected hosts have. Keys
  under `meshi.zhurko.de/` are meshi's own and refused. A label set
  this way merges: other labels stay.
- The power dialogs list the hosts (the first eight, then `… and 12
  more`) and say what the action does. Power off and reboot open with
  the focus on **Cancel**. When some of the hosts are claimed by a
  cluster, the dialog says so and offers **Force it**; without it, the
  API refuses power actions on those hosts.
- Each host gets its own request. A message at the bottom right says
  how it went: `Reboot: 3 hosts`, or `Reboot: 1 of 3 failed` with the
  first failures and their reasons. The label dialogs keep the
  failures in the dialog instead.
- `inspect`, `power-off-hard` and `reset` are not offered for several
  hosts at once; run them from a host's page.

[Security](security.md#operations-blast-radius-and-safety-rails) has
the safety rails around operations.

## A host's page

![The page of robot-main-2345672: the last operation, hardware from an SSH inspection with disks and network interfaces, the provider's details, the server's facts, maintenance and the description](images/ui-host.png)

A host's page is `/hosts/<namespace>/<name>`, such as
`/hosts/default/robot-main-2345672`. Above it, **Hosts** returns to
the list as you left it.

The header shows the host's name, phase, power, the status the
provider reports (`provider: running`), the server's name and ID, the
provider, the account (a link to the account's hosts), product and
location. Below it is the last operation.

### Operations

The buttons at the top right ask meshi for an
[operation](hosts.md#operations):

| Button | Shown | Asks first |
|---|---|---|
| **Refresh** | when the account's provider can describe servers | no |
| **Inspect** | when the account has inspection settings | no |
| **Power on** | when the host is not on | no |
| **Power off** | when the host is not off | yes |
| **Reboot** | always | yes |
| **⋮ → Power off (hard)…** | always | yes, and you type the host's name |
| **⋮ → Reset…** | always | yes, and you type the host's name |

![The confirmation of a reset: it says what a reset does and wants the host's name typed](images/ui-confirm-reset.png)

- The dialogs say what the action does to which server. Those that
  switch off or reboot open with the focus on **Cancel**, so a stray
  Enter does not confirm them. The button of a typed confirmation
  stays off until the name is right.
- On a claimed host every power action asks, and offers **Force it**.
- The buttons are off while the host's last operation is pending or
  running (`An operation is running on this host`), and the power
  buttons when the account's provider cannot switch power. Hover over
  a button to see why, or what it does.
- When the API refuses a request, the dialog stays open with the
  reason; a request without a dialog shows the reason in a message.
  [Hosts](hosts.md#when-an-operation-is-refused) lists the reasons.

The last operation shows the action and its state, who asked and when,
how long it took and its message:

| State | Means |
|---|---|
| `Pending` | asked for; meshi has not started it yet. A request shows as `Pending` at once, also one made in another tab, by another user or with kubectl. |
| `Running` | under way, with a spinner. The hosts table shows a spinner next to the host too. |
| `Succeeded` | done; the message says what was found or done. |
| `Failed` | did not go through; the message, in red, says why. |

The page follows the operation as it runs, without a reload ([live
updates](#live-updates)). A refresh or an inspection that finishes
brings new provider details and hardware facts with it.

### The panels

- **Hardware**: where the facts come from (`source: catalog`,
  `source: provider API` or `source: SSH inspection`) and when they
  were collected; the CPU, cores, architecture and memory; the disks,
  with device, model and serial number after an inspection; the
  network interfaces with MAC address and speed; and the provider's own
  description of the hardware, where it gives one. A host without facts
  says `No hardware facts yet` and what reads them.
  [Hosts](hosts.md#hardware-facts) explains the sources.
- **Provider details**: what the provider reports beyond the listing,
  in its sections (for a Robot server its contract, features and reset
  types), with when it was read.
- **Conditions**: type, status, reason, message and since when.
- **Server**: the addresses and server ID (each with a copy button),
  the server's name, account, provider, kind, product, location,
  architecture, price and namespace, and the cluster machine that
  claimed it, if any.
- **Operations**: the **Maintenance** switch, which applies at once,
  and the **Description**, notes for the operators. Type and choose
  **Save description**, or **Cancel**.
- **Labels**: see [below](#labels).
- **SSH inspection**: when the host was last inspected, the
  fingerprint of its SSH host key, and the last error. While an
  inspection runs it says `Benihime is logged in over SSH and reads the
  hardware. This takes up to a minute.`
- **Timeline**: when the host came into the inventory, when its
  server was first and last seen, and when its details were read.
- **Remove from inventory**: **Delete from inventory**, after you type
  the host's name. The server is not touched; if the account still
  lists it, the next sync brings the host back as `Pending`, without
  your labels and description. A claimed host cannot be deleted.
  [Hosts](hosts.md#removing-a-host) has more.

Times such as `3 minutes ago` show the exact time when you hover over
them.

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

## Accounts

![The accounts page: cloud-main and robot-main synced, robot-lab failing to sync with HTTP 401](images/ui-accounts.png)

The accounts page (`/accounts`) has a card per account, in the chosen
namespace. A card shows:

- the name, the state, the provider and namespace, and the
  description;
- the last sync's error, when there is one;
- **Hosts** (a link to the account's hosts), **Last sync**,
  **Interval** and **Last attempt**;
- **Can**: the provider's capabilities, such as `describe` and `power`;
- **Labels**: the host labels the account puts on its hosts;
- the Secret with the credentials, and the SSH inspection settings.

| State | Means |
|---|---|
| `Synced` | the last sync went through |
| `Sync failing` | the account is ready, but its last sync failed: the error is on the card |
| `Not ready` | meshi cannot use the account, for example because its Secret is missing or incomplete: the card says why |
| `Paused` | no syncs and no operations until it is resumed |
| `Waiting for first sync` | new; the first sync has not run yet |

[Troubleshooting](troubleshooting.md#accounts) explains each failure.

The buttons at the bottom of a card:

- **Sync now** lists the account's servers at once
  ([syncing now](accounts.md#syncing-now)); off while the account is
  paused.
- **Pause** and **Resume** ([pausing](accounts.md#pausing-an-account)).
  Resuming syncs at once.
- **Edit** opens the account's settings ([below](#editing-an-account)).
- **Delete** removes the account after you type its name. Its hosts go
  with it, and so do the Secrets meshi made for it; the servers at the
  provider are not touched. While one of its hosts is claimed by a
  cluster, the API refuses, and the dialog says which host.

### Adding an account

**Add account** opens a dialog in two steps. First, choose the type:

![Add an ISP account, step one: Hetzner Robot or Hetzner Cloud](images/ui-add-account.png)

Then **Next**, and fill in the account:

![Add a Hetzner Cloud account, step two: name, namespace, description, the API token, sync settings and SSH inspection](images/ui-add-account-details.png)

- **Name**: lower-case, at most 40 characters. Host names start with
  it (`cloud-lab-100001`).
- **Namespace**: the one chosen in the top bar, or the manager's
  default namespace when all are shown.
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
- **Inspect hardware over SSH**: see [inspection
  settings](#inspection-settings).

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
  replaces them in the Secret and keeps a `url` set there with kubectl.
  For a Secret of your own the box is off: change that Secret instead
  ([rotating credentials](accounts.md#rotating-credentials)).
- **SSH inspection**: **Keep**, **Change** or **Remove** the settings,
  or **Set up** for an account without them. Removing deletes a key
  Secret meshi made.

Only what you changed is sent.

### Inspection settings

The SSH inspection part of both dialogs:

- The key: **Paste a private key** (without a passphrase; meshi keeps
  it in the Secret `<name>-ssh`, owned by the account), **Use an
  existing Secret** (the key under `ssh-privatekey`), or, when editing,
  **Keep the current key**.
- **User** (default `root`) and **Port** (default `22`).
- **Inspect automatically**: meshi inspects the account's hosts by
  itself, once each ([which ones](accounts.md#running-inspections)).

Authorize the matching public key on the servers first; [ISP
accounts](accounts.md#ssh-inspection) walks through it, and
[security](security.md#ssh-inspection) explains what the key can do.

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

## Roles: admin and viewer

![The page of a host as the viewer sees it: the read-only badges and no action buttons](images/ui-viewer.png)

| | `admin` | `viewer` |
|---|---|---|
| Hosts page | everything, with selection and bulk actions | search, filters, sorting; no checkboxes |
| A host's page | operations, maintenance, description, labels, delete | everything shown, nothing to change |
| Accounts | add, sync, pause, edit, delete | the cards, with when each account was created |

A viewer sees `read-only` in the top bar and on a host's page. Viewers
still see the whole inventory, addresses and serial numbers included.
[Security](security.md#roles) has the roles; the API refuses a
viewer's changes with `403` whatever the UI shows.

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
- In a table, the host's name is a link; Tab reaches it, the copy
  buttons, the checkboxes and the column headers, which sort.
- Menus (**Columns**, **Labels**, **Power**, **⋮**) open with Enter,
  Space or the down arrow; the arrow keys, Home and End move, Escape
  closes.
- Dialogs keep the focus inside and close with Escape, except while
  they save. Dialogs that switch off, reboot or delete open on
  **Cancel** or on the field to type the name into.
- Screen readers hear the hosts count and the selection count when
  they change, a host's operation state and message when they change
  (not the times that tick), and the messages at the bottom right
  (errors as alerts). The live indicator is a status. Phase dots,
  icons and copy buttons have names, such as `Phase Available`, `In
  maintenance` and `Copy IPv4 address of robot-main-2345673`.
- The pictures of Benihime are decoration (the text next to them says
  everything), except the sign-in scene, which has a description.
- With reduced motion asked for in the operating system, nothing
  moves.

## See also

- [Hosts](hosts.md): maintenance, labels, operations and hardware facts
  in depth, with kubectl and the API.
- [ISP accounts](accounts.md): credentials per provider, settings,
  rotating, SSH inspection.
- [Security](security.md): tokens, roles, the proxy mode, the safety
  rails of operations.
- [REST API](api.md): what the UI calls.
- [Troubleshooting](troubleshooting.md#api-and-ui): when the UI does
  not sign in, refuses changes or does not update live.
- [Brand](brand.md): Benihime, the colors and the pictures.
