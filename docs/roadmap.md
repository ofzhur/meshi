<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Roadmap

meshi is built in steps, each usable on its own: first an inventory of
the servers you rent, then provisioning those servers into Cluster API
clusters, then more ISPs. This page says what is done and what is
planned.

Plans are plans: nothing here has a date, and an item on this page is
not a promise that it will ship in this form. The order within a step
can change, and so can the details as the work shows what is needed.
If you want to move an item forward, open an issue first
([contributing](../CONTRIBUTING.md)).

## Order of work

The stages in the order this page plans them. The clusters UI and the
add-ons wait for step 2 but not for each other, and step 3 does not
wait for them:

| Stage | What | Status |
|---|---|---|
| [Step 1](#step-1-the-inventory-this-version) | the inventory of Hetzner Robot and Cloud servers: operations, API, UI, sign-in and roles | done |
| [Inventory fixes](#first-inventory-fixes) | the server's name shown first; the ISP in the provider column; your price and your date; archived servers; a link to the project; one namespace unless you want more | done (the install record moved to [OS installs](#os-installs-without-a-cluster)) |
| [Acquisition and OS installs](#next-host-acquisition-and-os-installs) | a host is `Available` only after meshi has examined it; SSH with a password, also one that is a single server's; OS profiles, and OS installs on hosts outside any cluster, with a key meshi generates where you give none; reverse DNS | in progress: 24 of 28 [parts](#the-parts-in-order) done, the latest of them Talos on a server, new servers that meshi moves into the rescue system by itself, accounts whose hosts are `Available` only while their servers wait in the rescue system, the clean shutdown of a server before it starts there, a server that waits there for its install, an install that starts from there, also one that keeps the data, a person looking first at the servers that were there before, a login of a server's own, replacing a server's system while its data stays, OS installs on servers outside any cluster, from the UI and the API, and a person deciding what happens to a server's disks |
| [A database instead of Kubernetes](#soon-a-database-instead-of-kubernetes) | meshi on SQLite or PostgreSQL: standalone on a machine without Kubernetes, or in a cluster whose API it may not use | in progress: meshi runs on SQLite on one machine, as a package with a service, with Docker Compose or as one binary, with commands for what needs `kubectl` elsewhere; in releases from v0.1.0-rc.2 on. Several meshis share a database on a PostgreSQL server, with the same commands, from v0.1.0-rc.6 on. What comes next is the chart with a database |
| [Two-factor sign-in from the start](#soon-two-factor-sign-in-from-the-start) | a new meshi asks for a person with a password and an app code instead of a shared token; can be turned off on purpose, and an update changes nobody's sign-in | done, in releases from v0.1.0-rc.6 on: a new meshi starts with it, with the chart, with clusterctl and without Kubernetes, and asks for a code again before somebody is let in or gets a right; the UI says what an installation from before lacks |
| [Terminals on hosts](#soon-terminals-on-hosts) | a shell on a server with one click in the UI, for administrators with a second factor; off until somebody turns it on | done, in releases from v0.1.0-rc.7 on: a button on the host's page opens it, with the limits, the records and the ways out |
| [Secrets in Vault](#then-secrets-in-vault) | every secret meshi keeps in Vault where Vault is set up: ISP credentials, SSH keys (yours and generated) and passwords, sign-in secrets; a walkthrough from an empty cluster to meshi with Vault | planned |
| [Step 2](#step-2-provisioning) | Cluster API machines from the inventory, clusters with Talos on your own servers first | in progress: the machines of a cluster take free hosts, get Talos installed, and give their servers back with the disks erased. There is [a guide to a first cluster](cluster-api.md#a-first-talos-cluster), which was tried on two servers of Hetzner Cloud, and on no dedicated one yet. Cluster templates, other systems, and control planes in pods come after it |
| [Clusters in the UI](#clusters-in-the-ui) | creating and managing clusters in meshi's UI, once step 2 provisions | planned |
| [Add-ons](#add-ons) | CNI, DNS, authentication, backups, ingress and Cloudflare on those clusters, with their upgrades, once step 2 provisions | planned |
| [Monitoring and self-recovery](#monitoring-and-self-recovery) | vital signs from a central monitoring system; power-cycling hung servers and alerts, off by default; once add-ons work | planned |
| [Step 3](#step-3-more-providers) | more ISPs: OVHcloud, DigitalOcean, Linode, Vultr, PXE | planned |
| [ISP firewalls](#isp-firewalls) | firewall profiles at the ISP, attached to hosts; needs a design of its own | later |
| [Kyverno policies](#policies-with-kyverno) | optional guardrails next to Vault: no Secrets where Vault keeps them, signed images, policy reports for audits; a policy add-on for the clusters meshi provisions | later |
| [Later](#later) | other ideas, hardware health among them | later |

## Step 1: the inventory (this version)

Done. meshi finds the servers in your ISP accounts, knows their
hardware, keeps them in the management cluster and lets you operate
them. [Design](design.md) describes how.

- **Two custom resources.** `MeshiAccount` (`macct`), one per ISP
  account, and `MeshiHost` (`mhost`), one per server, in
  `infrastructure.cluster.x-k8s.io/v1alpha1`, namespaced and labeled
  for clusterctl. Kubernetes keeps them: RBAC, audit logs and GitOps
  apply.
- **Two providers.** Hetzner Robot (`hetzner-robot`, dedicated
  servers) and Hetzner Cloud (`hetzner-cloud`, the servers of a
  project), through [ump](https://github.com/ofzhur/ump)'s provider
  layer.
- **The sync worker.** Lists every account each `syncInterval` (15
  minutes by default), at once on request (Sync now, the
  `sync-requested` annotation) or after a change to the account; backs
  off after errors and for 5 minutes after a rate limit; at most two ISP
  calls of one account at a time; accounts can be paused. New servers
  appear as `Pending` and become `Available` once their details are read
  (and, where the account has
  [acquisition](#acquisition-before-available) on, once they are
  acquired); servers that are gone become `Missing` and are never
  deleted by meshi.
- **Hardware facts.** From Hetzner Robot's product catalog, from
  Hetzner Cloud's server types, and from an SSH inspection with a key
  you provide, on request or, where the account turns `auto` on, by
  itself for running hosts not inspected yet: it runs read-only
  commands, records the server's host key at the first inspection and
  refuses a different key later. Facts from an
  inspection rank above the API's, the API's above the catalog's.
- **Operations.** `refresh`, `inspect`, `power-on`, `power-off`,
  `power-off-hard`, `reboot` and `reset`, asked for by an annotation on
  the host (from the UI, the API or `kubectl annotate`), run by the
  host controller one per host and several hosts at a time, and
  recorded in the host's status with who asked, when, and how it went.
- **Labels and intent.** System labels that describe each server
  (account, provider, server ID, kind, location, product,
  architecture), labels an account puts on all its hosts, your own
  labels, a maintenance flag and a description per host.
- **A REST API.** `/api/v1` with an `admin` and a `viewer` token,
  `--auth-mode none` for use behind an authenticating proxy, a live
  event stream, and an OpenAPI description ([REST API](api.md)).
- **Sign-in and roles.** People sign in as themselves once
  `publicURL` is set: through an identity provider (Google, GitHub,
  Microsoft Entra ID, GitLab, Okta, Keycloak, Auth0 or any OpenID
  Connect provider), or as local users with a password and TOTP. Four
  roles (`viewer`, `operator`, `admin`, `user-admin`) are given per
  namespace by role bindings; sessions, lockout, throttles and an audit
  log of sign-ins and changes come with it. A new meshi starts with it, [with
  the chart](helm.md#how-people-sign-in) and [without
  Kubernetes](install.md#the-first-sign-in); without `publicURL` meshi
  works with the two shared tokens as before
  ([authentication](authentication.md), [security](security.md)).
- **A web UI.** The hosts table with search, filters, sorting and bulk
  actions; the host page with hardware, addresses, provider details,
  labels, operations and conditions; accounts; summary cards of hosts
  by phase, cores, memory and monthly cost; the sign-in page and the
  administration of users, role bindings and sessions; light and dark
  ([web UI](ui.md)).
- **One binary, one chart.** The controllers, the API and the UI in one
  process, installed with Helm or clusterctl
  ([installation](install.md)).

Step 1 does not provision anything. The fields step 2 needs are in the
types already: a host's `spec.consumerRef` and the phase `Claimed`.
What is on a claimed server is the cluster's, whoever claimed it: meshi refuses to install it, to move it to the
rescue system, to hold or release it, and to decide about its disks, the API
refuses to archive or delete it, and power actions need `force` ([claimed
hosts](hosts.md#claimed-hosts)). Only an install in the name of the machine that
claimed it runs there, of Talos so far, and gives the node its provider ID
([installing a claimed host](hosts.md#installing-a-claimed-host)).

## First: inventory fixes

Done, as the first piece of work, before [host acquisition and OS
installs](#next-host-acquisition-and-os-installs): the server's name
shown first, the ISP in the provider column, your price and your date,
archived servers, the link to the project, and one namespace unless you
want more. Small changes to what step 1 shows and keeps, each on its
own. The record of what meshi installed, planned here at first, moved to
[OS installs](#os-installs-without-a-cluster), which it needs.

### The server's name shown first

Done. A host's object name stays its account's name and the server's
ID, `robot-main-2345678`, for hosts that exist and for new ones: no
host is renamed or made again. The server's name at the ISP, which the
sync reads into `status.provider.serverName`, is what people see first
instead ([host names and server names](hosts.md#host-names-and-server-names)):

- **The UI** titles a host with the server's name: the link in the
  hosts table, the host page's heading and breadcrumb, the bulk
  actions' lists, the dialogs and the messages. The object's name shows
  under the title where the two differ; where the server's name is
  empty, the object's name is the title. The table sorts by the title,
  and its search finds either name. Typed confirmations still want the
  object's name, and say so ([UI](ui.md#the-table)).
- **The API** lists hosts by namespace, then server name, then object
  name, the order the UI shows ([REST API](api.md#hosts)).
- **kubectl** shows the server's name in the SERVER column right after
  NAME, which kubectl always puts first, and selects by it:
  `kubectl get mhost --field-selector status.provider.serverName=web-1`
  ([selectable fields](reference.md#meshihost-selectable-fields)).

Why not name the object after the server: a Kubernetes name is unique
in its namespace, lower-case, limited in its characters, and cannot
change. Server names promise none of that: they repeat across accounts (two
accounts may each have a `web-1`), Hetzner Robot lets a server have no
name or one that is no valid object name (`DB server #1`), and a server
renamed at the ISP would need its host deleted and made again, losing
its identity, its events and the links to it. A stable name with the
server's name shown first works for every server and never changes
under scripts, links or the step 2 claims, which use the object.

### The ISP in the provider column

Done. The UI used to show Hetzner Cloud servers with a generic cloud
icon and the word "Cloud", Robot servers with a server icon and
"Robot", which says too little once [step 3](#step-3-more-providers)
brings more ISPs. Now every place that shows a provider (the hosts
table, its filter, a host's page, the account cards and the add-account
dialog) names the ISP and its product, "Hetzner Cloud" or "Hetzner
Robot", after a neutral mark per ISP: its initial in a badge of meshi's
own colors ([ISP marks](brand.md#isp-marks)). The table sorts by that
name; the filter lists the provider types the server supports, while
links keep the account type (`provider=hetzner-robot`).

The names come from one registry in the UI, by account type, which
step 3's providers add to; where one account type lists several kinds
of servers, it can name a product per kind. A test fails when a
supported provider type has no entry. No ISP logo is used: one comes
only where the ISP's terms allow it.

### Your price and your date

Done. A host's price was only what the ISP reports, where it reports
one (`status.price`): Hetzner Robot reports none, and auction servers
often need theirs written by hand. Its date was when the host object
was made. Now ([your price and your
date](hosts.md#your-price-and-your-date)):

- **Your price.** `spec.price` (amount, currency, month or hour) wins
  over the ISP's. The host's page shows it with `yours` and what the
  ISP says, the hosts table marks it, and the monthly cost counts it.
  The cost card also says how many hosts have no price at all.
- **Your date.** `spec.since`, the day the server came to you (when you
  ordered it, for example), wins over the day meshi first saw it
  (`status.firstSeen`), which the host page's Timeline now shows
  instead of when the object was made.
- **Changed** on the host's page by operators and admins, with
  `PATCH /api/v1/hosts/...` (`price`, `since`, `null` removes), or with
  `kubectl patch`. Kubernetes validates both fields, and the API
  refuses them, naming the CRD, where the cluster's CRDs are older than
  meshi ([upgrade](install.md#crds-and-new-fields)). CI now also checks
  that `make generate` changes nothing.

The record of what meshi installed moved to [OS
installs](#os-installs-without-a-cluster), which it needs.

### Archived servers

Done. A host whose server was gone stayed `Missing`, and removing it
deleted what meshi knew. Now a person archives a server they gave up
([archiving a host](hosts.md#archiving-a-host)):

- **On the host itself.** `spec.archive` holds the reason, who
  archived it and when, and its price and date at that moment; the
  phase is `Archived`, before every other. The host keeps its object,
  its labels and its history; it has no owner, so it outlives its
  account, and an account added again with the same name leaves it
  archived.
- **What can be archived**: any host no cluster holds and with no
  operation under way, `Missing` or still listed. The UI asks for an
  optional reason and warns when the ISP still lists the server without
  saying it is cancelled. **Restore** undoes it.
- **Not counted.** An archived server counts in neither the hosts list,
  capacity nor monthly cost, also while the ISP still lists it; the
  cost card counts those the ISP still lists. meshi runs no operations
  on it, the sync keeps its status current, and its listing state shows
  on the new **Archive** page.
- **History.** Every host now has `status.history`, the last 100
  events of its life: discovered, phase changes, missing and listed
  again, the operations people asked for, archived and restored. Its
  types are open, so the OS installs and step 2's claims add theirs
  (installations, the clusters that held the host) without a CRD
  change.
- **Kept** until you delete the host, which needs `hosts.delete`.
  Archiving needs `hosts.update`; it is recorded with its reason in the
  audit log ([security](security.md#archiving)).

### A link to the project

Done. Every page of the UI ends with a footer: meshi's version, linked
to its release on GitHub when it is one (it moved there from the top
bar, where it showed only on wide screens), its author, Oleg Zhurko,
and **Source on GitHub**, the repository. The sign-in page shows the
same under its card, without the version ([UI](ui.md#the-footer)).

### One namespace unless you want more

Done. Finding hosts does not need namespaces, and most installations
do not use them. meshi keeps accounts, hosts and OS profiles in one namespace by
default, `defaultNamespace` (`default` unless you set it), and while
they are all there the UI leaves namespaces out: no namespace
switcher, no namespace field when adding an account, no namespace next
to accounts, hosts and OS profiles, and role bindings made in the UI are for every
namespace, also those added later ([installation](install.md#one-namespace-or-several),
[UI](ui.md#one-namespace)).

Several namespaces stay an option for those who separate teams or
tenants, as Cluster API's own objects do. The UI shows them with
`multiNamespace: true` (`--multi-namespace`), when `watchNamespaces`
names several, or as soon as the accounts, hosts and OS profiles a person
may read are in more than one namespace; meshi logs it when that happens.
`GET /api/v1/info` reports it per person (`multiNamespace`). It is
presentation only: meshi watches, and the API takes and checks,
namespaces as before. To make the one namespace a boundary, watch only
it ([security](security.md#restricting-meshi-to-namespaces)).

Step 2 is affected: a cluster's `MeshiMachine`s live in the cluster's
namespace, so with the one inventory namespace they claim hosts from
another namespace. They may where meshi's configuration lists theirs
([a listed namespace](cluster-api.md#list-a-namespace)).

## Next: host acquisition and OS installs

Planned after the [inventory fixes](#first-inventory-fixes), before
[secrets in Vault](#then-secrets-in-vault) and [step
2](#step-2-provisioning). Reverse DNS, SSH with a password, [a login of a
server's own](hosts.md#a-server-with-a-login-of-its-own), the keys
meshi generates ([a key meshi makes](#os-installs-without-a-cluster)),
what an inspection records, acquisition through the running system and,
when a person asks for it, through the rescue system
([acquisition](#acquisition-before-available)), the look at what is on
the disks (there as well), operations of several steps that survive
restarts (below), OS profiles ([OS profiles](profiles.md)), leaving a
server alone ([the hold](#os-installs-without-a-cluster)), a person's
decision about the disks ([what happens to a server's
disks](hosts.md#what-happens-to-a-servers-disks)) and installing an
operating system on a server outside any cluster, from the UI and the
API ([installing an operating
system](hosts.md#installing-an-operating-system)), also in an old
system's place while its data stays ([keeping the
data](hosts.md#keeping-the-data)), and [Talos](hosts.md#talos), are done;
the rest is not built yet.
Four changes to the inventory:

- a host becomes `Available` only after meshi has examined the server
  itself, its **acquisition**: over SSH on its running system, or
  through the ISP's rescue system where a person asks for it (both done:
  [acquisition](#acquisition-before-available)) or the account allows it
  (planned). An account can keep the way before that, where every host
  nobody holds is `Available`;
- SSH with a **user and a password**, besides a key, for that
  examination (done: [SSH with a password](#ssh-with-a-password));
- **installing an operating system** on a host from the UI or the API,
  for servers that are to run outside any cluster (done: [OS
  installs](#os-installs-without-a-cluster));
- the **reverse DNS** of a host's addresses, from the UI or the API
  (done: [reverse DNS](#reverse-dns)).

Step 2 builds on them: it claims only `Available` hosts, and it
installs with the same installation. Acquisition through a rescue
system and installs also change what step 1 promises ([what meshi never
does by itself](concepts.md#what-meshi-never-does-by-itself)): a rescue
system means a restart of the server, and an installation erases its
disks. Those promises are rewritten together with the code, not before;
for a rescue system and an install a person asks for, they are.

### The parts, in order

| Part | Status |
|---|---|
| Reverse DNS, and operations that take parameters | done |
| SSH with a password | done |
| Keys meshi generates | done |
| What an inspection records: the maker, model and serial numbers, the firmware, the disks' identities | done |
| Operations of several steps that survive restarts | done |
| The acquisition gate, through the running system | done |
| The servers that were there before wait for a person | done |
| meshi's key on a server after a password login, where the account allows it | planned |
| A login of a server's own: a user, a port, and a password or a key for one server | done |
| Acquisition through the rescue system, when a person asks for it | done |
| A server that waits in the rescue system, when a person moves it there | done |
| The old system shuts down before a server starts into the rescue system | done |
| `Available` only while the server waits there, where the account says so | done |
| Making many servers ready at once, and saying before the move what may happen to their disks | done |
| A server that waited there and restarted goes back by itself, and new accounts have it so | done |
| A new server with nothing but a fresh system goes there by itself, where the account says so | done |
| What is on the disks, seen at acquisition | done |
| Rescue boots by meshi itself for hosts that are off, where the account allows it | planned |
| OS profiles: ump's published ones and your own | done |
| Leaving a server alone: the hold, and its release | done |
| A person decides what happens to a server's disks | done |
| An account's rule that also erases new servers with more than a fresh system on their disks | planned |
| OS installs without a cluster: the install, the record | done |
| An install starts in the rescue system where the server waits | done |
| Replacing the system and keeping the data | done |
| Keeping the data on a server that waits in the rescue system | done |
| Talos, with its machine configuration | done |
| Erasing the disks on release | planned |

What ump adds for these parts is in its releases v0.11.0, v0.11.1,
v0.12.0 and, for Talos, v0.14.0 and v0.15.0.
The installs also need ump's rescue image, which is published as version
2026.12.16; meshi loads that version unless `--ump-rescue-version` names
another.

### Acquisition before `Available`

Done: through the running system, and through the rescue system when a
person asks for it. That meshi boots servers that are off into a rescue
system by itself, where the account allows it, is still to come.

Without acquisition, a host is `Available` once it is listed, not in
maintenance, not held, not claimed, and one `refresh` has read its
details from the ISP ([phases](concepts.md#phases)). The sync worker
asks for that `refresh` itself when it creates a host, so a new account's
servers are `Available` within minutes, and nobody has logged in to any
of them ([requests meshi makes by itself](concepts.md#requests-meshi-makes-by-itself)).
The `inspect` operation logs in to the running system over SSH with the
account's key or password ([SSH with a password](#ssh-with-a-password)),
runs read-only commands and records the hardware and the server's host
key. It does not touch the phase, and the account's
`auto` asks for it only on hosts that are on, not held and not claimed
([SSH inspection](accounts.md#ssh-inspection)).

What changes:

- **A gate.** Done. A host is `Available` only once it is acquired:
  meshi has logged in to the server, recorded its hardware and its host
  key, and found nothing that rules it out, or a person accepted the
  host as it is. Until then it stays `Pending`, with a condition that
  says why ([acquisition of a host](hosts.md#acquisition)). Step 2
  claims only `Available` hosts, so this gate decides what clusters get.
- **A setting.** Done. Acquisition first, or the way before it, where
  every described host that nobody has claimed and that is neither held
  nor in maintenance is `Available`. Maintenance stays the way to keep a
  single host out for a while; a server that is in use is [left
  alone](#os-installs-without-a-cluster). The setting is per account
  (`spec.acquisition`), and an account without it keeps the way before;
  accounts added through the UI or the API start with it on
  ([accounts](accounts.md#acquisition)).
- **Through the running system.** Done. The `acquire` operation logs in
  with the account's key or password, as `inspect` does, without a
  restart, and reads the disks' health where the login is root. meshi
  asks for it by itself on servers that came after acquisition was turned
  on, for a few hosts of an account at a time. This
  is the usual way.
- **Through the rescue system**, for servers meshi cannot log in to, or
  that run no system yet. Done, when a person asks for it, with the
  host's object name typed ([acquiring through the rescue
  system](hosts.md#acquiring-through-the-rescue-system)). The
  `acquire-rescue` operation arms the ISP's rescue system, which Hetzner
  Robot and Cloud offer, with the account's key, has the server shut down and
  starts it there, logs in over SSH, collects, disarms the rescue system and
  boots the
  server back into its own system, or switches it off again when it was
  off. ump's library brings the server in and disarms
  (`install.EnterRescue`, `install.LeaveRescue`). In a rescue system
  meshi is root. An inspection already reads most of what the report of
  ump's own rescue image has
  ([ump](https://github.com/ofzhur/ump/blob/65bcb278285ca53761e03f09fee4363067f61fa7/images/rescue/overlay/usr/local/sbin/ump-pxe#L125-L156)),
  without `dmidecode`: the DMI data (vendor, model, serial numbers and
  UUID) from `/sys/class/dmi/id`, the disks' WWNs (and their firmware
  revisions, which the report lacks), and whether the server booted by
  UEFI or BIOS ([what an inspection
  runs](accounts.md#what-an-inspection-runs)); the serial numbers and
  the UUID need root. The report's product version, chassis serial
  number and `efibootmgr` output are not read. The script's acquisition
  mode adds the BMC (IPMI: its presence, MAC and IP address, not the
  whole `ipmitool lan print`) and a health summary per disk.
- **A server that waits in the rescue system.** Done, when a person asks
  for it: an `acquire-rescue` with `then=wait` leaves the server there,
  with password logins turned off, and nothing of its own runs until
  somebody installs on it or starts it from its disks ([a server that
  waits](hosts.md#a-server-that-waits-in-the-rescue-system)). meshi looks
  at it every ten minutes, and says on the host when it left. An install
  [starts from there](hosts.md#an-install-on-a-server-that-waits), without a
  restart before ump's rescue system runs; one that keeps the data [where the old
  system shut down before the move](hosts.md#keep-on-waiting). One that waited there and restarted meshi [moves
  back](hosts.md#when-a-server-that-waits-restarts), where the account wants its
  servers there. The first time a person moves it, but for new servers (below).
- **The old system shuts down first.** Done, for every `acquire-rescue`:
  meshi presses the ISP's power button for the server, waits until the ISP
  says that it is off, and starts it into the rescue system. One that does not
  shut down within 15 minutes runs on, unless the person allowed the reset, or
  decided that everything on its disks may go ([how it
  goes](hosts.md#the-old-system-shuts-down-first)). Tried on Hetzner Cloud with
  the images of eight systems. On a Robot server it is still to be tried: the
  press on real hardware, a power that Robot does not tell, and the order in
  which the firmware boots.
- **`Available` means: ready for an install.** Done, where the account says
  so (`acquisition.rescue.required`): its hosts are `Available` only while
  their servers wait in the rescue system ([servers that wait
  there](accounts.md#servers-that-wait-in-the-rescue-system)). Accounts added in the
  UI or through the API start with it; for every other it is off until somebody turns
  it on. Turning it on or off restarts nothing.
  The UI asks once for each account that has not answered, and shows of
  every `Available` host whether it is ready or runs its own system. The
  moves of an account start one after another, so that they fit into the
  ISP's limit ([hosts](hosts.md#one-move-after-another)). One dialog makes [many
  servers](hosts.md#many-servers-at-once) ready, and asks before the move what
  may happen to their disks later. A server that a restart took out goes back by
  itself, with a clean shutdown, at most 3 times in 24 hours, and only while nobody
  has used it since or wants its data kept
  ([hosts](hosts.md#when-a-server-that-waits-restarts)).
- **New servers go there by themselves.** Done, where the account says so
  (`acquisition.rescue.newServers`, which only the UI's dialog for a new account has
  ticked): a server that comes while meshi is watching, lets it in with the account's key
  alone, proves that its system was just made and that nobody used it, and holds nothing
  else, is shut down and moved into the rescue system. Every other one waits for a person
  ([new servers](accounts.md#new-servers-by-themselves)). This was the last part of
  servers that wait ready for an install. In December 2026 it was tried on a real server
  of Hetzner Cloud that was rebuilt for it: its Ubuntu 26.04 waited in the rescue system 3
  minutes after its first start, went back there after a restart, and was installed from
  there; and with empty disks it was ready in the rescue system that it was handed over in.
  Still open is a trial with a server that is really ordered, at Hetzner Cloud and above all
  at Hetzner Robot. Of the system that Robot's installer makes, only the answer is known, from
  a run of it by hand: it proves that it is new. Where an image does not, the server waits for
  a person.
- **What is on the disks.** Done. An acquisition, either way, and an
  inspection also look at the partitions, volumes and file systems, with
  ump's `pkg/disks`, and the host says whether there is data, an old
  system only, whether they look empty, or that it cannot tell ([what is
  on the disks](hosts.md#what-is-on-the-disks)). Looking writes nothing.
- **A person decides what happens to the disks.** Done. A server with
  anything on its disks waits for a person, who chooses to keep the data
  and replace the system, to erase everything, to choose disk by disk,
  or to leave the server alone, and sees what is gone and what stays;
  ump makes the decision and says
  what goes and stays, meshi says in a line its way and how much is
  lost, and it starts nothing ([what happens to a server's
  disks](hosts.md#what-happens-to-a-servers-disks)). An acquisition that
  ends well on such a server keeps its host `Pending` until the
  decision lets others use it; hosts acquired before keep their phase.
  A later look that finds something the decision does not cover stops
  it from counting, and one that loses data runs out after 30 days.
- **A rule for new servers.** Done for those that hold nothing but a fresh system: meshi
  decides by itself that this may be erased, where [the account has it take its new
  servers](accounts.md#new-servers-by-themselves). The decision ends as soon as a look finds
  more there, or somebody takes the server. Planned: a rule for new servers with anything
  else on their disks.

Design points and risks:

- **A restart of a server in use.** A rescue boot restarts the server. meshi
  shuts its system down before that, and ump's own command restarts it with a
  hard reset
  ([ump](https://github.com/ofzhur/ump/blob/65bcb278285ca53761e03f09fee4363067f61fa7/internal/cli/image.go#L482)):
  an outage of whatever runs on the server, and a new account's servers
  are often in production. Today meshi switches power and boots a rescue
  system only on someone's request, to move a server back that somebody
  had moved there, or for a new server that nobody used yet, where the
  account says so ([what meshi never does by
  itself](concepts.md#what-meshi-never-does-by-itself), [safety
  rails](security.md#operations-blast-radius-and-safety-rails)). So
  acquisition boots a rescue system only when a person asks for it and
  types the host's object name, as for `reset` (done). An account will
  be able to let meshi do it by itself for hosts that are off, not held
  and not in maintenance (planned).
- **Changes at the ISP.** When it arms a rescue system with a key, ump
  first registers the key in the Robot account or the Cloud project,
  and the ISP keeps it there
  ([ump](https://github.com/ofzhur/ump/blob/65bcb278285ca53761e03f09fee4363067f61fa7/internal/provider/hetznerrobot/hetznerrobot.go#L281-L309),
  [keys](https://github.com/ofzhur/ump/blob/65bcb278285ca53761e03f09fee4363067f61fa7/docs/keys.md#L70-L74)).
  The account's `status.keysAtISP` lists the keys meshi registered.
  Done too: with `registerKey`, on for accounts added in the UI or
  through the API, each sync keeps the account's key there, so that you
  can choose it when you order a server ([the key at the
  ISP](accounts.md#the-key-at-the-isp)).
- **Many steps, minutes long.** Done: the framework. An action may have
  several steps, each with its own time limit, and a deadline for the
  whole. The host's `status.lastOperation` records each step before it
  starts, so after a restart meshi resumes at that step: a step that is
  safe to repeat runs again, one that can check first checks, and one
  that can do neither ends the operation and its cleanup runs. An
  operation that fails, runs out of time, is cancelled or whose host is
  archived cleans up after the steps that started. Cancel is in the UI
  and the API ([operation states](concepts.md#operation-states)). The
  first action with several steps is acquisition through the rescue
  system.
- **Rate limits.** Robot allows 200 requests an hour per account
  ([accounts](accounts.md#rate-limit-and-sync-interval)). One
  acquisition through the running system costs none, or one for the
  product catalog. One through the rescue system costs about 16 (keys, arming,
  the shutdown, the start, the reset back, power reads), so a large account
  acquired that way takes hours. Done too: such moves start one after another, as
  many in an hour as the limit leaves room for ([one move after
  another](hosts.md#one-move-after-another)).
- **Host keys.** Done. A rescue system has a new host key at every boot.
  Robot reports its fingerprints when it arms one, and meshi checks
  them; Hetzner Cloud reports none, so that login trusts whatever key
  answers first, and only where the account says so
  (`acquisition.rescue.trustFirstHostKey`). At both, the system that answers says what
  it runs from first: one on a disk is not the rescue system. The key
  recorded for the installed system stays apart.
- **Servers handed over in the rescue system.** Done. An ISP hands over a
  server in its rescue system that was ordered without an operating
  system. meshi acquires it there by itself, where the account's key was
  chosen for it, and keeps no host key of it, as that ends with the next
  restart ([a server in the ISP's rescue
  system](accounts.md#a-server-in-the-isps-rescue-system)). A new one with empty
  disks is ready there without a restart. It does not
  wait either for a power that Robot does not tell.
- **Hosts that exist.** Done. An upgrade changes nothing: existing
  accounts keep the way before until someone turns acquisition on. Hosts
  that are `Available` at that moment stay so. Claimed, held, missing and
  archived hosts and those in maintenance do not: they wait for
  acquisition once they come back. meshi logs in to none of the servers
  that are there at that moment by itself: a person looks at each, and
  takes it or leaves it alone ([servers that were there
  before](concepts.md#servers-that-were-there-before)). That holds for a
  new account too, whose servers all were there before.

### SSH with a password

Done. meshi logs in over SSH with a key, a password or both, per
account ([a password instead of a key, or as
well](accounts.md#a-password-instead-of-a-key-or-as-well)), for
inspections and for acquisition through the running system:

- **The account's settings.** `spec.inspection.sshKeyRef` is optional,
  `passwordRef` names a Secret with the key `password`, and Kubernetes
  refuses settings with neither. The user and the port are the
  account's, as for the key.
- **The key first.** With both, meshi offers the key, then the password
  by password login and by keyboard-interactive login, in one
  connection. A wrong password fails with `the server refused the
  password`, naming the ways meshi tried, and the automatic inspection
  tries the host again only after an hour.
- **Only to a host key meshi knows.** A password goes only to a server
  whose host key an inspection has recorded, unless the account sets
  `passwordToNewHostKey`, which is documented as a risk: someone between
  meshi and the server at the first connection gets the password. A
  key recorded by a first login with the account's key is only as
  trustworthy as that login, and the docs say to check it
  ([security](security.md#ssh-inspection)). A password Secret that an
  account names as its ISP credentials is refused.
- **Where it lives.** The API and the UI write it into the Secret
  `<account>-ssh-password`, labeled as managed and owned by the account,
  and set, replace or remove it. The API never returns it (only
  `passwordSet`), meshi never logs it or puts it in events, conditions,
  the history or the audit log, and the audit log records who set,
  replaced or removed it. Vault comes with [secrets in
  Vault](#then-secrets-in-vault).
- **Weaker than a key**, as the docs say: a key can be held to meshi's
  addresses with `from=` and `restrict` in `authorized_keys`, a password
  cannot, and one password for a whole account opens every server that
  has it.
- **For one server.** A server with a user, a port, a password or a key
  that no other server of the account has gets [a login of its
  own](hosts.md#a-server-with-a-login-of-its-own). Its password goes only to
  a host key that a person confirmed, and meshi removes the login once an
  install has replaced the server's system.

Left for later: meshi putting the key it generated for the account on a
server after a password login (an opt-in per account, with `from=` and
`restrict`) is still to come; it is for a key meshi generated only, not
for one you give. Rescue boots need no rescue password: meshi arms the
rescue system with the account's key, given or generated, and never uses
the password Hetzner returns. Many servers take no password logins, and
the systems ump installs set no password at all
([ump](https://github.com/ofzhur/ump/blob/65bcb278285ca53761e03f09fee4363067f61fa7/docs/concepts.md#L115-L124)):
a password is for getting in the first time.

### OS installs without a cluster

Done. A person installs an operating system on a server that is to run
outside any cluster, from the host's page, the API or an annotation
([installing an operating
system](hosts.md#installing-an-operating-system), [from the
UI](hosts.md#installing-a-system-from-the-ui)). meshi brings the server
into ump's rescue system, checks its disks against the person's
decision about them, runs ump's installer with a profile (operating
system, disk layout, users and their keys, userdata, firewall), starts
the new system and looks at it, as `ump server reinstall` does
([ump](https://github.com/ofzhur/ump/blob/65bcb278285ca53761e03f09fee4363067f61fa7/docs/concepts.md#L126-L146)).
Step 2 runs the same installation on hosts that a cluster has claimed
([what meshi provides](#what-meshi-provides)).

What it brought:

- **An install operation.** Done: `install` on a host, from the host
  page, the API or an annotation, with an OS profile (the operating
  system, the disk layout, users and their keys) and the hostname, for
  servers that are to run outside any cluster. The host page asks about
  the disks first, then the system, and shows on one page what is gone,
  what stays and what happens.
- **One installation for both.** Done for the standalone install: it
  calls ump's installation library, and step 2 calls the same code with
  bootstrap data, so it is built and tested once.
- **Replace the system and keep the data.** Done ([keeping the
  data](hosts.md#keeping-the-data)): the new system takes the old one's
  place, its root is formatted, and every other volume stays and is
  mounted where it was. The server is shut down first, not reset, and
  what the installer says it would write is compared with the decision.
  On a server that waits in the rescue system, and that shut down before, it
  [starts from there](hosts.md#keep-on-waiting).
  Ubuntu and Debian can be installed so; NixOS, Arch Linux and Talos
  keep data on other disks only, with *disk by disk*. Kept volumes in a
  new disk layout come later.
- **A held host.** Done: the hold and its release ([held
  hosts](hosts.md#held-hosts-and-release)). Whoever knows that a server
  is in use leaves it alone (`hold`, with a note that says why): its
  phase is `Held`, no cluster can claim it, it cannot be archived or
  deleted through the UI or the API, and meshi starts nothing on it by
  itself. Someone with `hosts.install` releases it (`release`), and the
  disks stay as they are.
- **The host is held while it installs.** Done, with the reason
  `Install`: an install holds the host from its first step, so no
  `MeshiMachine` claims it, and it stays `Held` afterwards, while it
  runs the new system for you, until someone with `hosts.install`
  releases it. No install touches a server that was left alone, until
  it is released. A release keeps the disks; the choice to erase them
  comes later.
- **A key meshi makes, where you give none.** Done, through the API
  and the UI ([SSH inspection](accounts.md#1-generate-a-key)): an
  account added with SSH on and no key of your own gets an Ed25519 key
  that meshi generates, in the Secret `<account>-ssh` (in Vault once
  [Vault](#then-secrets-in-vault) is set up). Its private half is never
  shown, logged or downloadable; its public half and fingerprints are
  on the account's card and in `status.ssh`. A new key comes only when
  someone asks for one. Accounts in GitOps and in the Helm chart name a
  Secret of their own, and a key you give always wins. An install puts
  the account's public half on the new system, for its administrator,
  a key meshi made as well as one you give.
- **Guarded more than a reset.** Done. An installation erases every disk
  ([ump](https://github.com/ofzhur/ump/blob/65bcb278285ca53761e03f09fee4363067f61fa7/docs/concepts.md#L150))
  unless it is told which: meshi's install writes only to the disks a
  person's [decision](hosts.md#what-happens-to-a-servers-disks) names,
  and erases only what it lists; right before the first write the disks
  are compared with the decision once more, and any difference stops it
  with nothing written. A Hetzner Cloud Volume is erased only where the
  decision names it. The install needs a permission of its own,
  `hosts.install`, which `operator` and `admin` hold per namespace; the
  UI and the API want the host's object name typed out, as for
  `acquire-rescue`, which the API checks; it is refused on a `Claimed`
  host and on one that was left alone; and it is recorded like every
  operation, with who asked, when and how it went, on the host and in
  the audit log ([safety
  rails](security.md#operations-blast-radius-and-safety-rails)). ump's
  library asks for no confirmation; meshi does
  ([ump](https://github.com/ofzhur/ump/blob/65bcb278285ca53761e03f09fee4363067f61fa7/docs/library.md#L125-L129)).
- **Progress and restarts.** Done. An installation can outlast the 10
  minutes an operation of one step has: the install is an operation of
  13 steps, with its progress, that goes on after meshi restarts (`step`,
  `progress` and the checkpoint of `status.lastOperation`, [many
  steps](#acquisition-before-available)). The host page groups the
  steps and marks where writing begins; before that, a cancel starts the
  old system again.
- **OS profiles in meshi.** Done ([OS profiles](profiles.md)): the UI
  and the API list the profiles ump publishes, seven of which meshi
  offers (Ubuntu 26.04 and 24.04, Debian 13 and 12, NixOS 25.11, Arch
  Linux, Talos 1.15), and profiles of your own, a kind of their own,
  `MeshiOSProfile`. meshi checks yours with ump. The install operation
  installs both, and the lists say which ump's installer covers
  (`installable`); one that meshi cannot install is shown with the
  reason.
- **Talos.** Done ([Talos](hosts.md#talos)), in the releases from
  v0.1.0-rc.7 on: an install of it takes the machine configuration as
  well, which meshi keeps only until the install has ended. In December
  2026 it was tried on two servers of Hetzner Cloud: a control plane, its
  worker and Debian over both again; on no dedicated server yet.
- **What meshi installed, and when.** Done: each host keeps a record of
  its last 10 installations (`status.installs`): when, which profile and
  system, the host name, the administrator, the versions, the decision
  about the disks, who asked, and the operation; the host page shows it
  in the panel **Installs**. The image fields the ISP reports matter
  less now.

What ump adds for it: the installation library meshi calls, which is
also on step 2's list. It is `pkg/install`
([ump](https://github.com/ofzhur/ump/blob/26d538b33e14ce1841291d57cf65607cb600aa86/docs/library.md#the-installation)),
in the ump version meshi uses, and meshi's install runs it.
The server must reach ump's storage for the installer and the image.

### Reverse DNS

Done. meshi reads the reverse DNS (PTR) entries of a host's addresses
at every refresh into `status.reverseDNS`, kept apart from
`status.addresses`, which the sync rewrites
([reverse DNS](hosts.md#reverse-dns)):

- **The host page** shows the name next to each address in the
  **Server** panel; who holds `hosts.operate` and `hosts.update` sets
  or removes an entry in a dialog, everyone else sees the names.
- **The operation `set-rdns`** takes the parameters `ip` and `name`
  (`""` removes the entry), and is recorded like every operation:
  `status.lastOperation`, the history, events and the audit log.
- **Operations take parameters.** An operation request has `params`,
  non-secret strings that a table in the API types checks per action,
  with each action's permission and capability. The API checks the
  action's own permission on top of the route's (`set-rdns` needs
  `hosts.update`), and the audit log records the action, `force` and
  the parameters.
- **Only what is safe to repeat runs again** after meshi stopped mid
  operation: an explicit list of actions, so that an action added later
  is never sent twice by mistake.
- **An entry changed in Robot's web interface** shows at the first
  refresh 10 minutes after meshi last read the account's list: meshi
  keeps that list for 10 minutes.

### Open questions on acquisition and installs

Most are answered; what is built from the answers is in [the
parts](#the-parts-in-order).

- **The phase**: answered and built: `Pending` until acquired, with a
  condition `Acquired` that says why.
- **The setting**: answered and built: per account. Accounts added
  through the UI or the API start with acquisition on, which a flag and
  a chart value can change; accounts that exist at the upgrade, and
  those from GitOps that do not name it, keep the way before.
- **The running system as a way in**: answered and built: a login to it
  acquires a host, without a restart, and is the usual way.
- **Rescue by itself**: answered: never, unless the account allows it.
  Built for [new servers](accounts.md#new-servers-by-themselves) that nobody
  used yet; still to come for hosts that are off and not in maintenance, held,
  claimed or archived.
- **What acquisition records**: answered and built. Inspections read the
  DMI data from `/sys/class/dmi/id` (the system's maker, model, serial
  number and UUID, the board's and the BIOS's), each disk's WWN, serial,
  model and firmware revision, and whether the server booted by UEFI or
  BIOS ([what an inspection runs](accounts.md#what-an-inspection-runs)).
  The acquisition adds the BMC's presence, its MAC and IP address, and a
  health summary per disk (`smartctl`, or `nvme smart-log`), as root
  only. What rules a host out: a disk that reports it is failing, fewer
  disks than the provider names, or less than 95% of the memory it
  names. A person may accept such a host all the same, with a note,
  which is recorded ([accepting a host](hosts.md#accepting-a-host)).
- **Credentials per host**: answered and built: one user and password per
  account, next to the key ([SSH with a password](#ssh-with-a-password)),
  and for a server that is different [a login of its
  own](hosts.md#a-server-with-a-login-of-its-own), which replaces the
  account's settings as a whole.
- **meshi's key after a password login**: answered: meshi keeps using
  the password; an opt-in per account will put the key meshi generated
  for the account on the server once, recorded in the host's history.
  It is still to come, and only for a key meshi generated.
- **After a standalone install**: answered: held until someone with the
  right to install releases it; the disks stay as they are unless that
  person chooses to erase them. The hold, the release and the install
  are built; the choice to erase on release is not. A server that a
  *cluster* gives back is another matter: it is to be erased by default
  ([releasing hosts](#what-meshi-provides)).
- **Keys meshi generates**: answered: one Ed25519 key per account, a
  new key only when someone asks for one (**New key…**, `POST
  .../ssh-key`), and no download of the private half: only meshi uses
  it ([SSH inspection](accounts.md#1-generate-a-key)).
- **Who may install**: answered: a permission of its own,
  `hosts.install`, held by `operator` and `admin` per namespace. It
  allows installs, decisions about the disks and the release of held
  hosts.
- **Attached volumes**: answered: an install writes to the provider's
  volumes, such as Hetzner Cloud Volumes, only where the decision about
  the disks names them (the decision lists them unticked), and never to
  USB or read-only disks.

## Soon: a database instead of Kubernetes

meshi is a UI and an API for a fleet of servers, and that is useful
without Cluster API. Its first release, v0.1.0-rc.1, needs
Kubernetes: accounts, hosts, people and credentials are objects of the
Kubernetes API ([design](design.md#principles)). Two kinds of users need
something else:

- **Standalone.** Whoever has servers but no Kubernetes, and does not
  want to run it for an inventory, starts meshi on a machine of their
  own: one program and a database.
- **In a cluster, without its API.** Where meshi runs as an ordinary
  Deployment, but may not have custom resources, cluster-wide rights or
  a service account token, its data goes into a database as well.

What holds in any design:

- **Kubernetes stays a store of equal rank.** Nothing changes for
  installations that use it, and [step 2](#step-2-provisioning) needs
  it: Cluster API's controllers work with objects in their cluster.
- **The same UI and the same API.** The UI never talks to Kubernetes,
  only to [the REST API](api.md), so both look and work the same. What
  only `kubectl` can do today needs a way through the API or the UI.
- **Credentials are never kept in the clear.** ISP tokens, SSH keys and
  passwords are in Kubernetes Secrets today. In a database they are
  encrypted, with a key that is kept outside it, or they are in
  [Vault](#then-secrets-in-vault) once that works.

**Built: the store.** meshi's code goes on using the Kubernetes client
for everything it keeps, controllers, watches and caches included. Below
it, a store inside the same process answers the requests from an SQLite
database, with the rules of the Kubernetes API and the CRDs, and with
credentials encrypted ([how it works](design.md#the-store-in-sqlite)).
meshi's own test suites pass on it as they do on an API server.

**Built: meshi on one machine.** `meshi --database sqlite:<file>` is the
whole program: controllers, API and UI, with everything in that file and
no connection to any cluster. [Installation](install.md#without-kubernetes)
says how to run it, and what is missing. An update keeps the database from
before it, and with the older version you can [go back to
it](install.md#update-and-go-back).

**Built: the commands.** What needs `kubectl` on Kubernetes, the program
does itself on a database: the first administrator's password, the shared
tokens, resets, the client secrets of identity providers, a server's
recorded host key, the session keys, and for the database a backup while
meshi runs, restore, a check, a new key for the credentials, and a way on
when that key is lost ([commands](install.md#commands)).

**Built: the packages, and the choice.** deb and rpm packages with a
service, files for Docker Compose, with HTTPS too, and archives with the
binary for Linux and macOS. The [quick start](../README.md#quick-start)
and [installation](install.md) begin with the choice between these and
Kubernetes. The releases have them from v0.1.0-rc.2 on.

**Built: PostgreSQL.** `--database postgres://…` has the same in a database on a
PostgreSQL server, for several meshis on several machines. One of them leads, and
another one takes over when it is gone. Backups are PostgreSQL's own. What a
failover may lose, meshi notices, and it sends no request to an ISP a second time
([with PostgreSQL](install.md#with-postgresql)). It was tried on test machines, and
on no fleet of anybody's yet. The releases have it from v0.1.0-rc.6 on. Such a
database gets a new key too, in two steps, as each machine has a copy of the key
file ([how](install.md#a-new-key-with-postgresql)), and there is a way on [when the key is
lost](install.md#when-the-key-is-lost-with-postgresql).

What follows, in this order:

1. **The chart with a database**, for a cluster whose API meshi may not
   use.
2. **Moving** from one store to the other: a database into Kubernetes, and
   back, and a file to a server. Until then there is no way but to begin anew. How it will work is
   still open.

The same storage is what [one inventory for several management
clusters](multi-cluster-inventory.md) would build on.

## Soon: two-factor sign-in from the start

Done, in the releases from v0.1.0-rc.6 on. An older meshi has two shared
tokens, and people sign in as themselves once somebody has written the
settings for it. A new installation asks for a person from its first start:
a password, and a code of an authenticator app such as Google Authenticator.
People of an identity provider need no code from meshi.

**Built: fit to be the default.** Nobody locks themselves out, and nobody
else gets in: the first administrator has role bindings of their own; a
lost phone needs one recovery code, also the last one; a reset of the
second factor gives a new password with it; the last person who can manage
access never becomes inactive; `localhost` and `127.0.0.1` are one place;
and over `http` a session's cookie alone opens nothing
([authentication](authentication.md#two-factor-authentication),
[security](security.md#over-http-the-value-of-the-page)).

**Built: the default without Kubernetes**, with a package, Docker Compose or
the binary. A new meshi has the account `admin`, with a one-time password
that a command prints, and no shared token. `--sign-in` turns the second
factor off, or takes the tokens. An installation that is there stays as it
is, and goes over with one line ([sign-in for
people](install.md#sign-in-for-people)).

**Built: the default on Kubernetes.** A new release of the chart makes
`admin` with a one-time password, asks for an app code, and accepts no
shared token; a value turns tokens on for scripts. With clusterctl one
creates the settings in place of the tokens. An upgrade changes no
installation that is there
([how people sign in](helm.md#how-people-sign-in)).

**Built: a code again** before somebody is let in or gets a right, so that
a session somebody took makes no second administrator. People of a provider
that tells of a second factor sign in there again; who has none that meshi
can check goes on as before
([asking again](authentication.md#asking-again-for-the-second-factor)).

**Built: the UI says it.** Settings has, for each way to sign in, what stands
against a stolen password or session, and where the second factor is turned
off. Whoever is there with the shared admin token reads what it is, and the
one line that brings people on this meshi. The only administrator is told so. The
set-up of an app says where the app keeps its codes, and how far a wrong clock
is off ([the UI](ui.md#roles-and-settings)).

**Left out**, for now or for good:

- app codes of meshi's own for people of GitHub and Google, who have a second
  factor there,
- passkeys and hardware keys,
- codes by SMS or e-mail,
- "remember this device",
- a date from which existing installations have to have a second factor,
- a token for each person.

## Soon: terminals on hosts

Done, in the releases from v0.1.0-rc.7 on. A button on a host's page opens a
shell on the server, without a key of one's own on it. For people whose role is
`admin`, with [a second factor
again](authentication.md#asking-again-for-the-second-factor) each time the last one
is older than 15 minutes, and off until somebody turns it on.

**The server.** The settings, who may, the login to the known and confirmed
host key, the limits of time and of idleness, the end of a terminal with everything
that ends it, the audit log and the host's history ([the
terminal](security.md#the-terminal), [the API](api.md#a-terminal-on-a-host), [turning it
on](install.md#terminals-on-hosts)).

**The page.** The button and why it is grey, the terminal itself, what happens
with a paste of several lines, keys for a phone, and the `ssh` command to copy for
whoever has a key of their own ([the page](ui.md#a-terminal-on-the-server)).

**Left out**, for now or for good:

- terminals for shared tokens and scripts, and a role of its own for terminals,
- terminals for people of GitHub and Google, whom meshi cannot ask for a second factor,
- a record of what was typed or shown, as it would hold passwords,
- a list of the open terminals with a button to end somebody's: signing the person out
  does it,
- files, forwarded ports and agents, several people in one terminal, and coming back to a
  shell after the connection broke.

<a id="next-secrets-in-vault"></a>

## Then: secrets in Vault

Planned, after [host acquisition and OS
installs](#next-host-acquisition-and-os-installs). meshi keeps ISP
credentials, SSH keys and passwords and its sign-in secrets in
Kubernetes Secrets today, the keys meshi generates included.
Vault (HashiCorp Vault or OpenBao) becomes a second place for them.
Where Vault is set up, it holds all of them: ISP credentials, SSH keys
(yours and those meshi generates), SSH passwords, the sign-in secrets
and the API tokens, and later the secrets of step 2 and of the
add-ons; none stays in a Kubernetes Secret beside it. In phases:

1. **The Vault backend.** An account names a secret in Vault
   (`credentialsRef: {vault: {path: ...}}`) or a Secret, as today; meshi
   writes only below a `managed/` part of the namespace's tree, with
   check-and-set; it logs in with its ServiceAccount token, with no
   static Vault token; `meshi vault-config` prints the policy it needs.
   Vault runs in the management cluster as a release of its own, or by
   side. With Vault set up, SSH keys and passwords and the sign-in
   secrets are kept there too. The chart's default stays Kubernetes
   Secrets.
2. **Vault by default.** Vault in the cluster becomes the default of the
   chart and the clusterctl components together, so a new installation
   keeps every secret in Vault from the start.
3. **Vault enforces namespaces**, with a Vault identity per namespace,
   for installations whose namespaces belong to different teams.
4. **SSH certificates** from Vault instead of stored keys, and the
   secrets of step 2 and of the [add-ons](#add-ons).

**A paved road.** One walkthrough runs everything, from an empty
management cluster to a working meshi: Vault or OpenBao in the cluster
or by side, meshi installed with clusterctl or Helm and wired to Vault,
sign-in through an identity provider, the first accounts and their
keys, and, once step 2 works, the first cluster. It comes with phase
1, is kept true by running it in the [full
checks](development.md#ci) as the kind test runs today, and
grows with each stage. Today the pieces are spread over [getting
started](getting-started.md), [installation](install.md), [Cluster
API](cluster-api.md) and [authentication](authentication.md), and
Vault has no walkthrough yet.

Until then: encryption at rest for Secrets with a KMS provider, few
people with `get` and `list` on Secrets, meshi's rights narrowed with
`watchNamespaces` and `rbac.scope`, and `sha256:` verifiers in the token
files ([security](security.md#secrets)).

## Step 2: provisioning

In progress. The aim: `clusterctl init --infrastructure meshi` together
with the control plane and bootstrap providers you choose, then a
Cluster API cluster whose machines are servers from the inventory.

Built so far: the kinds `MeshiCluster`, `MeshiMachineTemplate` and
`MeshiMachine`, in the namespaces that somebody lists. A machine [takes a free
server](cluster-api.md#7-clusters-on-your-servers) for a cluster with Talos, has it
[installed](hosts.md#installing-a-claimed-host), reports it to Cluster API, and has it [given
back](hosts.md#giving-a-claimed-host-back) as its `Machine` is deleted, with what the cluster
left on the disks erased. [A first Talos cluster](cluster-api.md#a-first-talos-cluster) goes
through it step by step. A check of the [full checks](development.md#ci) does the same with
the real Cluster API and Talos's two providers, on servers that it plays, and another one with
[real Talos on virtual machines](development.md#clusters-in-qemu). In January 2027 it was tried
on two servers of Hetzner Cloud. **Not tried yet**: a dedicated server, and a control plane of
three. Next come the other targets below.

meshi becomes an infrastructure provider in Cluster API's sense (see
the [Cluster API book](https://cluster-api.sigs.k8s.io/)): it gives a
cluster its machines. Two other providers do the rest. The control
plane provider decides how the control plane runs, the bootstrap
provider how a server becomes a node ([Cluster API
concepts](https://cluster-api.sigs.k8s.io/user/concepts)). The
infrastructure providers for Hetzner (CAPH), AWS (CAPA) and Google
Cloud (CAPG) split the work the same way. So step 2 is built for
several control plane and bootstrap providers from the start: nothing
in meshi may assume kubeadm, cloud-init or control plane machines.
meshi itself creates no servers: a cluster's machines are servers you
already rent.

### Targets

In this order:

1. **A Kamaji control plane with Talos workers.**
   [Kamaji](https://github.com/clastix/kamaji) runs the control plane
   as pods in the management cluster, a hosted control plane, through
   its [Cluster API
   provider](https://github.com/clastix/cluster-api-control-plane-provider-kamaji).
   The cluster has no control plane machines: every meshi host in it is
   a worker. The workers run [Talos
   Linux](https://github.com/siderolabs/talos), an operating system for
   Kubernetes without a shell, managed through its own API, and get
   their configuration through Talos's [bootstrap
   provider](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos).
2. **Talos control planes on meshi hosts**, with Talos's [control
   plane
   provider](https://github.com/siderolabs/cluster-api-control-plane-provider-talos)
   and its bootstrap provider.
3. **kubeadm on Ubuntu or Debian with cloud-init**: control planes on
   meshi hosts with Cluster API's kubeadm control plane provider, and
   kubeadm workers under it or under Kamaji. These are the providers
   that the first `clusterctl init` on a management cluster installs
   when you name no others.

Later: kubeadm on Flatcar with Ignition, RKE2, K3s, and k0s, hosted
by k0smotron or on meshi hosts.

Kamaji with Talos workers comes first because it asks the most of
meshi: the cluster has no control plane hosts, the control plane
provider writes the endpoint, the bootstrap data is not cloud-init,
and nothing on the workers sets their provider IDs, so meshi is meant
to set them ([provider IDs](#what-meshi-provides)). Neither Kamaji nor Talos
supports the combination out of the box, so it needs three
workarounds:

- Kamaji's provider must be told about `MeshiCluster`, with an alpha
  feature gate and rights its ClusterRole does not give.
- The workers' configuration is built from Kamaji's cluster CA and a
  bootstrap token of the new cluster, once Kamaji has made its control
  plane, and handed to Talos's bootstrap provider whole.
- A small signer stands in for trustd, the service on Talos control
  plane nodes that gives each worker the certificate for Talos's API.

meshi's cluster template for the combination is meant to carry them;
[Cluster API](cluster-api.md#kamaji-control-plane-and-talos-workers) explains each, with its sources.
[Cozystack](https://github.com/cozystack/cozystack) runs the
combination on virtual machines, with a hand-built worker
configuration and a signer.

Upstream, three things matter for the plan. Sidero Labs no longer
develops Talos's Cluster API providers actively and points to Omni,
its own system for running Talos clusters; without a support
contract, support for the providers comes from the community
([README](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/blob/e48ddd88a7f616fc133cdc73c537fd9ed3863360/README.md)).
Their versions for Cluster API's contract `v1beta2`, 0.7 of the
bootstrap provider and 0.6 of the control plane provider, are final
since 28 December 2026
([bootstrap](https://github.com/siderolabs/cluster-api-bootstrap-provider-talos/releases/tag/v0.7.0),
[control plane](https://github.com/siderolabs/cluster-api-control-plane-provider-talos/releases/tag/v0.6.0)).
Kamaji's authors publish only edge releases of Kamaji itself
([Cluster API](cluster-api.md#kamaji-control-plane-and-talos-workers)).

### Support matrix

**First target**: what step 2 aims at first, in the order of the
targets above. **Later**: planned after those, in no promised order.
**Not planned**: no work is planned. **Hosted**: the control plane
runs as pods in the management cluster, and the cluster has no
control plane hosts.

| Control plane | Workers (bootstrap data) | Status |
|---|---|---|
| Kamaji, hosted | Talos (Talos configuration) | first target |
| Talos on meshi hosts | Talos (Talos configuration) | first target |
| kubeadm on meshi hosts | kubeadm on Ubuntu or Debian (cloud-config) | first target |
| Kamaji, hosted | kubeadm on Ubuntu or Debian (cloud-config) | first target |
| kubeadm on meshi hosts, or Kamaji | kubeadm on Flatcar (Ignition) | later |
| RKE2 on meshi hosts | RKE2 (cloud-config) | later |
| K3s on meshi hosts | K3s (cloud-config) | later |
| k0s, hosted by k0smotron or on meshi hosts | k0s (cloud-config) | later |
| Kamaji, hosted | RKE2 or K3s | not planned |
| kubeadm on meshi hosts | Talos (Talos configuration) | not planned |
| Talos on meshi hosts | kubeadm on Ubuntu or Debian (cloud-config) | not planned |
| MicroK8s or Canonical Kubernetes | their own (cloud-config: [MicroK8s](https://github.com/canonical/cluster-api-bootstrap-provider-microk8s/blob/b5bdcb2386191c988eef5056840cf4002b8e1364/controllers/microk8sconfig_controller.go#L629), [Canonical Kubernetes](https://github.com/canonical/cluster-api-k8s/blob/25b67ac55cbc75d149f69bff5aa33ca1963ba53b/pkg/cloudinit/scripts/cloud-config-template)) | not planned |

The status is for Hetzner Robot and Hetzner Cloud. The ISPs of
[step 3](#step-3-more-providers) follow wherever ump can install their
servers. Kamaji with RKE2 or K3s workers is not planned because RKE2
and K3s agents join an RKE2 or K3s server
([RKE2](https://github.com/rancher/cluster-api-provider-rke2/blob/4b2b4b42dc423fab5dbb65a02edcfd8412f3e647/pkg/rke2/config.go#L47-L48),
[K3s](https://github.com/k3s-io/cluster-api-k3s/blob/f7ea2e2f01836d83ee96aec25511d434dee9a6ca/pkg/cloudinit/worker_join.go#L26)),
which Kamaji is not. Talos workers under a kubeadm control plane would
need the same stand-in for trustd as under Kamaji, since neither runs
one ([Cluster API](cluster-api.md#kamaji-control-plane-and-talos-workers)).
meshi installs none of these providers; you install them with
clusterctl next to meshi ([Cluster API](cluster-api.md#step-2-a-cluster-from-the-inventory-planned)).

### What meshi provides

- **`MeshiCluster`**: the cluster's control plane endpoint, the host
  and port of its API server. You give it, or the control plane
  provider writes it, as Kamaji's does; later meshi may make one. A
  `MeshiCluster` writes no endpoint it did not make, and is ready once
  host and port are set ([the endpoint](cluster-api.md#the-control-plane-endpoint)).
- **`MeshiMachineTemplate`**, for the machines of a control plane or a
  MachineDeployment: a **host selector** over the hosts' labels, an
  **OS profile** that says what ump installs (the operating system and
  the disk layout, in terms of ump's
  [profiles](https://github.com/ofzhur/ump/blob/main/docs/profiles.md)).
- **One machine kind for every ISP.** CAPH has a machine kind for
  Hetzner Cloud and one for Robot servers, and flavors that mix them,
  such as Cloud control planes with Robot workers
  ([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/02-topics/05-baremetal/01-introduction.md#L22-L26)).
  meshi has one, `MeshiMachine`: the template's host selector decides
  whether a machine gets a Robot or a Cloud server, and later one of
  step 3's (`meshi.zhurko.de/provider`, `/location`, your labels). So
  one cluster can take its control plane hosts from Hetzner Cloud and
  its workers from Robot. Its nodes then talk over the servers' public
  addresses unless a private network joins them, such as a Robot
  vSwitch joined to a Cloud Network or the WireGuard mesh over ump's
  private networks
  ([ump](https://github.com/ofzhur/ump/blob/main/docs/networks.md#mesh-roles)).
- **`MeshiMachine`**: one machine. Once the cluster's infrastructure is
  ready and the machine's bootstrap data is written, as the contract's
  reference workflow describes
  ([contract](https://cluster-api.sigs.k8s.io/developer/providers/contracts/infra-machine)),
  it **claims** (built) an `Available` host that matches the selector by
  setting the host's `spec.consumerRef`, with the API server's
  optimistic concurrency, so that two machines never get the same
  host. Hosts in `Maintenance`, `Pending`, `Missing`, `Held` or already
  `Claimed` are not claimed; when no host matches, the machine waits
  and says why.
- **Servers you already rent.** meshi creates and orders no servers,
  on Hetzner Cloud either: a machine that finds no free host waits.
  CAPH creates a Hetzner Cloud server for each machine and deletes it
  with the machine
  ([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/03-reference/03-hcloud-machine-template.md#L7)),
  and reuses existing servers only as an option
  ([server
  recycling](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/02-topics/06-advanced/05-server-recycling.md#L8-L11)).
  With meshi you create Hetzner Cloud servers yourself, by hand or
  with Terraform; they are in the inventory after the next sync or a
  Sync now.
- **Installation by ump**, from the rescue system, as `ump server
  reinstall` does today, with the bootstrap data next to the new
  system for its first boot. meshi reports the progress on the
  machine, goes on where it stopped after a restart, and needs no SSH
  into the new system, which Talos does not offer ([bootstrap data](cluster-api.md#bootstrap-data)).
  Built for Talos: meshi tries three times on the same server, and then waits for a person.
  It is the installation that [OS installs without a
  cluster](#os-installs-without-a-cluster) brought first.
- **Bootstrap data of any kind**: cloud-config, Ignition or a Talos
  machine configuration, which meshi passes on unchanged and never logs.
  Next to cloud-init's data ump writes meta-data that
  meshi makes for the machine: an instance ID, its hostname and its
  provider ID. A Talos configuration is read before the install, so that
  one that cannot work stops nothing, and ump adds the hostname and, on a
  dedicated server, the address.
- **What ump adds for it**: an installation library meshi can call;
  whole-disk images for Talos from Talos's Image Factory, with a
  schematic you choose (system extensions, kernel arguments: [Image
  Factory](https://github.com/siderolabs/image-factory/blob/3877f98c9b4f8bb613f6d6071ddbc33afe38eb54/docs/api.md#L267-L331)),
  later Flatcar; the seed that carries the bootstrap data; Ubuntu and
  Debian images with cloud-init for kubeadm (ump's come without it
  today: [operating
  systems](https://github.com/ofzhur/ump/blob/main/docs/oses.md#ubuntu)),
  with containerd, kubelet and kubeadm in the cluster's Kubernetes
  version, in the image as in CAPA's machine images, or installed at
  the first boot as in CAPH's quick start
  ([CAPA](https://github.com/kubernetes-sigs/cluster-api-provider-aws/blob/69821afbad1f7203401021b819948bc9398bca8d/docs/book/src/topics/images/amis.md#L3-L16),
  [CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/02-topics/03-node-image.md#L17-L30));
  firewall profiles for the ports a cluster needs; and a check that
  the new system is up that needs no SSH. Images you build yourself
  become OS profiles of your own.
- **Provider IDs** that name the server, not the Kubernetes object, so
  that they stay the same when a host object is created again:
  `meshi://<type>/<server-id>`, such as `meshi://hetzner-robot/2345678`,
  on every host. Cluster
  API matches a node to its machine by the node's `spec.providerID`.
  The kubelet sets it where the bootstrap data can give each machine
  its own value, as kubeadm's can through cloud-init's meta-data; a
  cloud controller manager sets it where one runs; otherwise meshi is
  meant to set it on the Node in the workload cluster once the node
  has registered, as the Metal3 provider does. For Talos that is not needed:
  ump writes the ID into the machine configuration as it installs, also into one
  that is the same for every machine ([provider IDs](cluster-api.md#provider-ids)).
- **Failure domains**: a `MeshiCluster` lists the locations its
  control planes may use as failure domains, and a `MeshiMachine`
  claims only a host in the failure domain Cluster API gives it, so
  that control planes spread over locations ([failure domains](cluster-api.md#failure-domains)).
  A machine also reports its server's address and its location. Built.
- **Networking**: the docs say which ports each combination needs
  ([addresses and ports](cluster-api.md#addresses-and-ports)) and which
  setups on Hetzner's networks were tested.
- **Cluster templates**, one per combination for `clusterctl generate
  cluster --flavor`, starting with Kamaji and Talos workers. The
  default template, used without `--flavor`, comes with kubeadm.
- **Upgrades and replacements.** Cluster API upgrades a cluster by
  replacing machines, and by default makes a new machine before it
  deletes an old one
  ([MachineDeployment](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/api/core/v1beta2/machinedeployment_types.go#L348-L377),
  [kubeadm](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/api/controlplane/kubeadm/v1beta2/kubeadm_control_plane_types.go#L630-L637),
  [Talos](https://github.com/siderolabs/cluster-api-control-plane-provider-talos/blob/d0a543f08d50374496c46fca6eedf702de037af3/api/v1beta1/taloscontrolplane_types.go#L115-L153)).
  On meshi a new machine is a free host that ump installs anew, so a
  rolling upgrade needs a free host that matches the selector, unless
  the template frees an old host first: `maxSurge: 0` for a
  MachineDeployment (with `maxUnavailable: 1`) or a kubeadm control
  plane of three or more machines
  ([webhook](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/controlplane/kubeadm/webhooks/admission/kubeadmcontrolplane.go#L359-L370)),
  `OnDelete` for a Talos control plane. With Kamaji only the
  workers are replaced; the control plane is upgraded as pods
  ([Kamaji](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/docs/content/guides/upgrade.md#L3-L13)).
  The cluster templates are meant to say which they use.
- **Releasing hosts** (built): when a machine is deleted, it orders its host back, and
  meshi erases what the cluster left on the server's disks, as the bootstrap data on them
  holds the cluster's secrets. That is the default, and whoever writes
  the machine or its template can turn it off; the host is then `Held`
  until a person looks at the server. The host keeps its `consumerRef`
  until the disks are erased, and only then goes back to the inventory:
  `Available` again, or `Maintenance` if it was flagged
  ([when a machine goes](cluster-api.md#when-a-machine-goes)). A machine orders
  nothing while its cluster is paused, or while `clusterctl move`
  deletes it from the old management cluster (it marks such objects
  with `clusterctl.cluster.x-k8s.io/delete-for-move`:
  [clusterctl](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/cmd/clusterctl/api/v1alpha3/annotations.go#L29-L33)),
  and a host whose machine has gone is not released by itself: it says so, and a person decides.

### Later in step 2

Once the first targets work:

- **ClusterClass.** Each combination also as a ClusterClass, which
  Cluster API turns on by default
  ([features](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/pkg/features/features.go#L115))
  and CAPH ships
  ([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/templates/cluster-templates/v1beta1/cluster-class.yaml)).
  meshi then adds the `MeshiClusterTemplate` the contract asks for
  ([contract](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/book/src/developer/providers/contracts/infra-cluster.md#L54)).
- **Health checks and remediation.** A failed machine is otherwise
  deleted and replaced, which on meshi means another free host and a
  new installation. A `MeshiRemediationTemplate` for Cluster API's
  MachineHealthChecks
  ([MachineHealthCheck](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/api/core/v1beta2/machinehealthcheck_types.go#L150-L155))
  is meant to reboot or reset the server with meshi's operations
  first, as CAPH's remediation templates reboot it
  ([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/02-topics/06-advanced/04-custom-templates-mhc.md#L7-L13)).
- **Autoscaling.** Cluster API's cluster autoscaler scales
  MachineDeployments, which on meshi claims and releases free hosts.
  Scaling from zero needs a `MeshiMachineTemplate` that reports the
  capacity of the hosts it selects
  ([contract](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/book/src/developer/providers/contracts/infra-machine.md#L534-L536)).
  Kamaji runs the autoscaler beside a tenant control plane
  ([Kamaji](https://github.com/clastix/kamaji/blob/e3935ec425d6ecdba886ce5224c910591d30a4b0/docs/content/cluster-api/cluster-autoscaler.md#L1-L13)).
  Machine pools, which CAPA maps to AWS's Auto Scaling groups
  ([CAPA](https://github.com/kubernetes-sigs/cluster-api-provider-aws/blob/69821afbad1f7203401021b819948bc9398bca8d/docs/book/src/topics/machinepools.md)),
  are not planned: an inventory has no such group.

### Open questions

- **The provider ID format**: answered: `meshi://<type>/<server-id>`
  (`meshi://hetzner-robot/2345678`) everywhere. Built for Talos on a [claimed
  host](hosts.md#installing-a-claimed-host). Hetzner's
  cloud controller manager needs IDs of its own, together with node names
  equal to the servers' names ([provider IDs](cluster-api.md#provider-ids)):
  whether a cluster may choose those as it is made is open.
- **An endpoint meshi makes itself**, for example a Hetzner Cloud load
  balancer through ump: whether, and how.
- **What happens to a server that a cluster gives back**: answered: its
  disks are erased by default, as they still hold the machine's bootstrap
  data with the cluster's secrets, and that can be turned off. Built ([when a
  machine goes](cluster-api.md#when-a-machine-goes)). The action `release`, which is a person's, goes on erasing nothing.
- **Upgrades without a spare host.** Should a host released during an
  upgrade go back to the same MachineDeployment or control plane
  first, as the Metal3 provider's `nodeReuse` does
  ([Metal3](https://github.com/metal3-io/cluster-api-provider-metal3/blob/38d25da3dd0d7f49f60a5e661704642166212518/docs/api.md#L592-L615)),
  and may it keep its data then, against an erase on release? Are
  Cluster API's in-place updates (alpha:
  [features](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/pkg/features/features.go#L121))
  or Talos's own upgrade worth supporting instead of a reinstall?
- **Servers on demand.** Should a machine that finds no free host
  create a Hetzner Cloud server through ump, and delete it with the
  machine, as CAPH does, and later on step 3's clouds? ump plans to
  create and delete cloud instances
  ([ump](https://github.com/ofzhur/ump/blob/65bcb278285ca53761e03f09fee4363067f61fa7/docs/roadmap.md#L155-L156)).
  This also decides whether the cluster autoscaler can add nodes
  beyond the inventory ([servers from the ISP](#servers-from-the-isp)).
- **Claims across namespaces.** A host lives in its account's
  namespace, a `MeshiMachine` in its cluster's: a `Machine`'s
  reference to it names no namespace
  ([Cluster API](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/api/core/v1beta2/common_types.go#L375-L401)).
  The inventory is one namespace by default
  ([one namespace](#one-namespace-unless-you-want-more)), and clusters
  live in namespaces of their own, so claims cross namespaces: a
  machine claims a host in the inventory namespace. Answered, and built: only
  clusters in namespaces that meshi's own configuration lists may do so.
  Whoever may create a `MeshiMachine` in a listed namespace may take every
  free server that its selector finds
  ([security](security.md#clusters-and-who-may-take-servers)).
- **`clusterctl move`.** It moves a cluster's `MeshiMachine`s but not
  the hosts they hold, nor the accounts. So meshi refuses the move for clusters
  on its hosts today ([pause, move and
  restore](cluster-api.md#pause-move-and-restore)). Should the new management
  cluster claim the hosts again by their provider IDs instead?
- **Kubernetes for kubeadm**: containerd, kubelet and kubeadm in ump's
  images, one image per Kubernetes minor version, or installed by the
  cluster template at the first boot?
- **OS profiles of your own** are a kind of their own,
  `MeshiOSProfile`, and belong to a namespace
  ([OS profiles](profiles.md#profiles-of-your-own)). Answered: a machine
  template names one of the inventory's namespace, not of its own.
- **Bootstrap data that does not stay on the disk**, served once per
  machine from a short-lived address, once Talos and cloud-init have
  been shown to fetch it that way.
- **Versions**: which of Kamaji's edge releases the templates pin.
- **The certificate signer** for Talos workers under Kamaji:
  talos-csr-signer or kamaji-trustd. The template is meant to ship one
  only after a review of its code.
- **Upstream**: propose `MeshiCluster` to Kamaji's provider, so that it
  needs no alpha feature gate, or stay on the gate.
- **A helper for Talos workers under Kamaji**, in meshi or upstream,
  that builds their configuration and runs the signer, if the template
  and the documented steps prove too much to do by hand; whether
  Talos's bootstrap provider can generate that configuration from
  Talos secrets made with Kamaji's CA; and whether such a cluster can
  be applied in one step
  ([Cluster API](cluster-api.md#kamaji-control-plane-and-talos-workers)).
- **Omni.** Omni, which Sidero Labs points Talos users to, connects
  machines through infrastructure providers of its own; its static
  providers manage servers you own and create none
  ([Omni](https://github.com/siderolabs/docs/blob/eb7bcd9146a1c1c295047b8cb8ce3626236d35bd/public/omni/infrastructure-and-extensions/infrastructure-providers.mdx#L21-L55)),
  as meshi does. Is an Omni provider backed by meshi and ump worth a
  look, as a way to Talos besides Cluster API?
- **Hetzner's networks**: which endpoints, which ways of giving
  Kamaji's control planes an address the hosts reach, and which
  private network between Robot and Cloud hosts work; and whether
  Talos reads its bootstrap data from a disk partition on dedicated
  servers, as it does on a Hetzner Cloud server. All of it is to be
  tested.

What you can do now to be ready: label your hosts the way you will
want to select them, put the servers that must never become cluster
machines in maintenance ([hosts](hosts.md)), and keep your accounts in
the one inventory namespace: machines claim hosts from
there, whatever namespace their clusters live in. [Cluster
API](cluster-api.md) sets up the management cluster and a cluster with Talos, and sketches the flow and objects
for kubeadm and for Kamaji with Talos workers.

## After provisioning: clusters in the UI and add-ons

Planned, once step 2 provisions clusters, and monitoring once add-ons
work: provisioning comes before a
UI that manages clusters, and before add-ons on them. Neither needs the
other. Add-ons work through objects in the management cluster without
the UI, and the UI offers add-ons in its form once they exist. Step 3's
inventory work does not wait for either.

### Clusters in the UI

Today meshi's UI covers the inventory: hosts, accounts, and the
administration of users and roles ([web UI](ui.md)). A step 2 cluster
is made with `clusterctl generate cluster` and `kubectl apply`
([Cluster API](cluster-api.md#step-2-a-cluster-from-the-inventory-planned)).
The plan: create, follow, scale, upgrade and delete clusters in meshi's
UI, a lighter tool than Rancher for clusters on meshi hosts.

- **A form made from ClusterClasses.** Once meshi ships its
  combinations as ClusterClasses ([later in step 2](#later-in-step-2)),
  the form is the class, the Kubernetes version, the class's variables
  and the host selector. Each variable carries an OpenAPI schema with
  its type, default and description
  ([Cluster API](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/book/src/user/guide/configuration/cluster-class/write-clusterclass.md#L264-L293)),
  so the form is generated, not written per combination, as Rancher's
  Cluster API UI does
  ([Rancher](https://github.com/rancher/capi-ui-extension/blob/2484ebfcb1ec994a8fa92130947ad5a65c705c3d/pkg/capi/components/CCVariables/index.vue#L124-L133)).
  Next to the selector the form shows the `Available` hosts it matches.
- **A cluster's page**: its machines and the hosts they hold, its
  conditions as `clusterctl describe` shows them, its add-ons, and its
  kubeconfig for those allowed to have it.
- **Objects, not calls.** The UI writes Cluster API objects as `kubectl
  apply` would, so GitOps and kubectl see the same clusters
  ([principles](design.md#principles)).
- **New rights.** The UI works through meshi's API, where every route
  names the permission it needs ([API server](design.md#api-server)):
  every cluster action needs a route and a permission of its own, and
  meshi's ServiceAccount needs rights on Cluster API's kinds and on
  those of the control plane and bootstrap providers, which it does not
  have today
  ([RBAC](security.md#what-meshis-serviceaccount-may-do)). A kubeconfig
  is full access to its cluster: handing one out is a permission of its
  own, recorded in the audit log.

Open: are clusters made with kubectl or GitOps only shown in the UI, or
changed there too? Does the form also offer the cluster templates, for
combinations that have no ClusterClass yet?

### Add-ons

Today the docs say to install a CNI by hand once a cluster is up;
Kamaji brings CoreDNS, kube-proxy and konnectivity and nothing else
([Cluster API](cluster-api.md#step-2-a-cluster-from-the-inventory-planned)).
The plan: meshi installs, configures, upgrades and removes add-ons on
its clusters: the CNI, DNS, authentication, backups, ingress
controllers and Cloudflare, and others such as certificates, the cloud
controller manager and [policies](#policies-with-kyverno). Which project fills each, external-dns,
Velero, cert-manager or Cloudflare's tunnels for example, is to be
chosen.

- **On top of what exists.** Cluster API's ClusterResourceSet applies
  manifests to matching clusters, but never deletes and corrects no
  drift
  ([proposal](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/proposals/20200220-cluster-resource-set.md#L340-L349)):
  enough for a first CNI, not for a lifecycle. Cluster API's add-on
  provider for Helm installs, upgrades and uninstalls charts on the
  clusters a selector matches, with no order between charts, no
  rollout cluster by cluster, and no health check beyond Helm's own
  wait
  ([types](https://github.com/kubernetes-sigs/cluster-api-addon-provider-helm/blob/3a3de42fb523c1c4f7113236259308df9475fa61/api/v1alpha1/helmchartproxy_types.go#L36-L112)).
  Sveltos has those
  ([spec](https://github.com/projectsveltos/addon-controller/blob/c6d09ae5a75c02ee119d893578533dc21d831e41/api/v1beta1/spec.go#L1061-L1196)),
  at the price of another project. Kamaji's own guide installs Cilium
  on its clusters with the Helm provider
  ([Kamaji](https://github.com/clastix/kamaji/blob/b7d8af5ca6716395ec8a6882da38cd5c7c2e4645/docs/content/cluster-api/openstack-infra-provider.md#L452-L465)).
  meshi adds the set of add-ons it knows, their tested versions per
  combination, and the UI.
- **One owner per add-on.** Kamaji keeps its three and moves kube-proxy
  with the cluster's Kubernetes version
  ([Kamaji](https://github.com/clastix/kamaji/blob/b7d8af5ca6716395ec8a6882da38cd5c7c2e4645/internal/resources/addons/kube_proxy.go#L335-L339));
  the rest belong to meshi's add-on mechanism. Two tools never manage
  the same add-on: Cilium in place of kube-proxy means turning Kamaji's
  kube-proxy off, which is to be tested.
- **Pinned versions.** An add-on is upgraded when someone changes its
  version, not when a chart changes upstream; the Helm provider follows
  the newest chart when no version is set. Cluster API's own plan
  upgrades add-ons together with Kubernetes through its lifecycle hooks
  ([proposal](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/docs/proposals/20220712-cluster-api-addon-orchestration.md#L97)),
  which sit behind the alpha `RuntimeSDK` feature gate
  ([features](https://github.com/kubernetes-sigs/cluster-api/blob/12912d1e072dbe7197eb585ecf1308189e893988/pkg/features/features.go#L123)).
- **The CNI comes with the cluster.** Nodes are not Ready without it,
  so it is part of creating a cluster, not a later step for a person.
- **Authentication is partly the control plane's.** OIDC for a
  cluster's API server is a control plane setting, flags or an
  authentication configuration file
  ([Kubernetes](https://github.com/kubernetes/website/blob/9ae9a382993e4ff3809b32d7882189455fd7ec24/content/en/docs/reference/access-authn-authz/authentication.md#L519-L532)),
  so that part goes into the control plane template; an identity
  broker such as Dex runs as an add-on.
- **Secrets.** Cloudflare API and tunnel tokens, backup bucket
  credentials and the cloud controller manager's Hetzner token belong in
  [Vault](#then-secrets-in-vault); meshi copies into a cluster only what
  its add-ons need.

Open: which mechanism, the Helm provider, Sveltos or a controller of
meshi's own? Are add-ons objects of meshi's, with a catalog, or plain
objects of that mechanism that meshi writes? Who may change a cluster's
add-ons? What happens to an add-on's data, such as backups and DNS
records, when it is removed?

### Monitoring and self-recovery

Planned after add-ons, because it needs a monitoring add-on in the
clusters. Today meshi knows a server's power state from the ISP and
nothing of its health.

- **Vital signs in meshi.** meshi reads the critical numbers of its
  hosts from a central monitoring system (load, memory, disks,
  temperatures, whether the node answers) and shows them on the hosts
  and in the summary.
- **Self-recovery, off by default.** Where you turn it on, meshi powers
  off and on a server that hangs, and raises an alert for a person to
  look at a server that restarted unexpectedly. It never does so
  without that setting ([what meshi never does by
  itself](concepts.md#what-meshi-never-does-by-itself)).

Open: which monitoring systems meshi reads (Prometheus first?); what
counts as hung, and how often meshi may power-cycle one server before
it stops and only alerts; where alerts go.

## Step 3: more providers

Planned. ump supports more ISPs than meshi does, and meshi's sync
worker, operations and API are not specific to Hetzner. Each provider
comes into meshi with its type in meshi's list of supported types, its
ISP, product and mark in the UI's
[registry](#the-isp-in-the-provider-column), a fake of its API for the
tests, and its page in [ISP accounts](accounts.md):

| Provider | ump type | What it is |
|---|---|---|
| OVHcloud | `ovh` | dedicated servers, VPS and Public Cloud instances |
| DigitalOcean | `digitalocean` | droplets |
| Linode (Akamai Cloud Computing) | `linode` | instances |
| Vultr | `vultr` | instances and bare metal |
| PXE | `pxe` | machines that boot over the network from ump's PXE server: your own hardware, or servers on an ISP's private network |

The inventory comes first for each; provisioning follows wherever ump
can install the provider's servers. The providers differ in what they
allow: DigitalOcean has no rescue system ump can use, so an
installation needs SSH access to the droplet beforehand, and a Vultr
server that does not let ump in is first reinstalled by Vultr with
ump's key. PXE machines have no power control in ump yet
(Wake-on-LAN, Redfish and IPMI are on [ump's
roadmap](https://github.com/ofzhur/ump/blob/main/docs/roadmap.md)), so
meshi cannot switch them either until ump can.
ump's [ISP pages](https://github.com/ofzhur/ump/blob/main/docs/isps.md)
say what each provider can do.

## Later

Ideas beyond step 3, in no particular order. Each needs a design before
it is planned.

- **Hardware health.** Today an inspection reads what a server has (CPU,
  memory, disks, network, from `lscpu`, `lsmem`, `/proc/meminfo`,
  `lsblk` and `ip`) and nothing of its health; an acquisition also reads
  whether each disk passes its own health check ([what an acquisition
  runs](accounts.md#what-an-acquisition-runs)). The idea: both also read
  the disks' SMART data (wear, reallocated sectors, power-on hours,
  error logs), memory error counts and hardware error logs, and the UI
  warns on the host and in the hosts table when a part is failing or
  worn. Which thresholds make a disk or a module risky needs deciding
  first.
- **Hardware requirements in selectors.** "At least 16 cores, 64Gi of
  memory and two NVMe disks" in a machine template. Label selectors
  match strings only, so this needs fields of its own that compare
  against the hosts' hardware facts.
- **Cost reporting.** Every host's price is in its status or, set by
  hand, in its spec, and the UI sums them per month today. Reports over time, per cluster, per
  account or per label, need a history that the custom resources do
  not keep.
- **Multi-tenancy.** Roles per namespace exist: a person sees and
  changes only the namespaces their bindings name. What is left: pools
  of hosts per team or tenant across namespaces, and Vault enforcing
  the namespace boundary as well (phase 3 above). The shared tokens
  still see the whole inventory ([security](security.md)).
- **Passkeys and WebAuthn** for local users, next to TOTP.
- **Personal API tokens** for automation, so that scripts act as a
  person or a named service with their own roles, instead of the shared
  tokens or a proxy.
- **SCIM provisioning**, and group lookups through Microsoft Graph or
  the Google Directory API, so that users and groups follow the
  identity provider between sign-ins.
- **Webhooks.** Admission webhooks, so that kubectl and GitOps get the
  checks the API makes today (deleting a claimed host, changing system
  labels, a malformed operation request); and perhaps notifications to
  other systems when a host goes `Missing` or an operation fails, which
  the API's event stream offers to clients that stay connected.
- **One inventory for several management clusters.** Proposed in
  [multi-cluster inventory](multi-cluster-inventory.md): a hub cluster
  or an inventory service with its own storage, with claims that hold
  across clusters.
- **A cloud controller manager of meshi's own**, for clusters whose
  hosts come from more than one ISP: Hetzner's accepts only its own
  provider IDs.
- **Roles of one binary.** The API, the UI and the controllers in
  processes of their own, chosen by a flag of the same binary
  ([below](#roles-of-one-binary)).
- **Servers from the ISP.** Ordering, creating, deleting and cancelling
  servers through the ISP's API, with ump's library making the calls
  ([below](#servers-from-the-isp)).
- **An installer of your own**, for an operating system or a bootstrap
  format meshi does not know: a script that ump runs in the rescue
  system with the bootstrap data as a file, as CAPH's custom
  provisioner does
  ([CAPH](https://github.com/syself/cluster-api-provider-hetzner/blob/a0aa0442394a25442ed477ac24c2209847a2d3c8/docs/caph/04-developers/06-custom-provisioner.md)).

### ISP firewalls

Hetzner Robot and Hetzner Cloud filter traffic in front of a server,
outside its own nftables or iptables. The idea: firewall profiles as
objects in meshi, created, changed and deleted there and attached to
hosts; Hetzner Robot and Cloud first, other ISPs as far as their APIs
allow. It needs a careful design of its own when its time comes, mainly
because one profile becomes many copies.

Today nothing writes such a firewall. ump reads a Robot server's
firewall only to warn, before a rescue boot, when it drops DNS answers
([ump](https://github.com/ofzhur/ump/blob/65bcb278285ca53761e03f09fee4363067f61fa7/docs/isps.md#L53-L60)).
ump's [firewall
profiles](https://github.com/ofzhur/ump/blob/65bcb278285ca53761e03f09fee4363067f61fa7/docs/firewalls.md)
are the installed system's nftables or pf rules, which is what step 2's
"firewall profiles for the ports a cluster needs" means. meshi reaches
ISPs only through ump, so ump needs a firewall capability first.

| | Hetzner Cloud | Hetzner Robot |
|---|---|---|
| The object | a firewall in a project, for many servers | one firewall per server; a template applied to a server replaces its rules |
| Attached by | server, or label selector | server |
| Rules | in and out, allow only (a rule has no action) | input and output, accept and discard, stateless |
| A change | replaces the rule list, as an action that runs a while | replaces the whole firewall, `in process` until applied |

Sources: hcloud-go
([types](https://github.com/hetznercloud/hcloud-go/blob/5aa96c837ce5cd8517420eb6a7430d31ebd01c51/hcloud/firewall.go#L32-L98),
[actions](https://github.com/hetznercloud/hcloud-go/blob/5aa96c837ce5cd8517420eb6a7430d31ebd01c51/hcloud/firewall.go#L280-L330)),
community.hrobot
([rules](https://github.com/ansible-collections/community.hrobot/blob/c6406c3c2354849c3480c9949c1a22aef0a0e59f/plugins/modules/firewall.py#L24-L143),
[status](https://github.com/ansible-collections/community.hrobot/blob/c6406c3c2354849c3480c9949c1a22aef0a0e59f/plugins/modules/firewall.py#L290-L295)),
[hrobot-rs](https://github.com/MathiasPius/hrobot-rs/blob/be17195557e982f537cfe7eaa3564ea3ae96489a/src/api/firewall/mod.rs#L62-L192).

For the design:

- **Copies.** A Cloud firewall belongs to one project, a Robot template
  to one Robot account: each is one meshi account. A profile used by
  several accounts, or by both ISPs, becomes a copy in each, and meshi
  has to keep the copies equal and say where they differ. On Robot each
  server's rules cost requests against the 200 an hour.
- **One rule model, compiled per ISP.** Allow rules become Robot accept
  rules in front of the discard Robot applies to the rest
  ([hrobot-rs](https://github.com/MathiasPius/hrobot-rs/blob/be17195557e982f537cfe7eaa3564ea3ae96489a/src/api/firewall/mod.rs#L119-L123)),
  plus the rules for answers that a stateless firewall needs (DNS on
  UDP port 53, ephemeral ports). Robot's discard rules have no
  counterpart in Cloud. The ISPs' limits on rules differ too; they are
  to be checked against Hetzner's documentation.
- **Locking yourself out.** A wrong rule cuts off SSH, which acquisition
  and inspection need, and the ports a cluster needs ([addresses and
  ports](cluster-api.md#addresses-and-ports)). Deleting a Robot
  firewall lets everything in
  ([hrobot-rs](https://github.com/MathiasPius/hrobot-rs/blob/be17195557e982f537cfe7eaa3564ea3ae96489a/src/api/firewall/mod.rs#L197-L202)).

### Policies with Kyverno

[Kyverno](https://kyverno.io) is a policy engine for Kubernetes. It runs
as an admission webhook
([Kyverno](https://github.com/kyverno/website/blob/82cc3559cdfb6637cbfeaf2a41c92920af99df42/src/content/docs/docs/introduction/how-kyverno-works.md#L11)); its
policies, written in CEL since Kyverno 1.20 retired `ClusterPolicy`
([1.20](https://github.com/kyverno/website/blob/82cc3559cdfb6637cbfeaf2a41c92920af99df42/src/content/blog/announcing-kyverno-release-1.20/index.md#L29-L51)),
validate, mutate, generate and delete objects and verify images
([policy types](https://github.com/kyverno/website/blob/82cc3559cdfb6637cbfeaf2a41c92920af99df42/src/content/docs/docs/policy-types/overview.md#L12-L22)), and
it records the results in policy reports
([reports](https://github.com/kyverno/website/blob/82cc3559cdfb6637cbfeaf2a41c92920af99df42/src/content/docs/docs/guides/reports.md#L8-L10)). It keeps no secrets,
which is [Vault's](#then-secrets-in-vault) job, and it cannot stop
anyone reading one: admission control sees writes, not get, list or
watch
([Kubernetes](https://github.com/kubernetes/website/blob/c315b7c4ff95a2967e21efa395742d9ce8b7ab2d/content/en/docs/reference/access-authn-authz/admission-controllers.md#L34-L38)).
RBAC and Vault decide who reads.

The idea, optional and off by default, once Vault and the add-ons work:

- **Guardrails in the management cluster.** Policies that come with
  meshi, for installations that run Kyverno: none of meshi's own
  Secrets (ISP credentials, SSH keys, sign-in secrets, API tokens) once
  Vault holds them, while Helm's release records and Cluster API's
  Secrets stay; meshi's own images only;
  and the checks meshi's API makes today (a claimed host is not
  deleted, system labels stay meshi's) for kubectl and GitOps too, the
  admission webhooks idea above.
- **Signed images.** The release workflow signs the image it pushes,
  next to the provenance and SBOM it attaches today, so that a policy
  can admit meshi's own images only
  ([image validation](https://github.com/kyverno/website/blob/82cc3559cdfb6637cbfeaf2a41c92920af99df42/src/content/docs/docs/policy-types/image-validating-policy.mdx#L91-L96)).
- **Evidence for audits.** Policy reports say which objects pass the
  policies and which fail, as they are now, not as a history: meshi
  shows them, and keeps or exports them over time as evidence for ISO
  27001, ISO 27017 and PCI DSS audits, next to Vault's audit log.
- **On the clusters meshi provisions.** Kyverno as an
  [add-on](#add-ons), with a set of policies per cluster (image
  signatures, required labels, a team's own rules), installed and
  upgraded like the other add-ons. The Pod Security Standards need no
  Kyverno: Kubernetes enforces them per namespace
  ([Pod Security Admission](https://github.com/kubernetes/website/blob/c315b7c4ff95a2967e21efa395742d9ce8b7ab2d/content/en/docs/concepts/security/pod-security-admission.md#L15-L24)).

Open:

- **Kyverno, or Kubernetes' own admission policies** for the rules
  meshi ships? ValidatingAdmissionPolicy (stable since 1.30) and
  MutatingAdmissionPolicy (stable since 1.36) run CEL in the API server,
  with nothing to install
  ([validating](https://github.com/kubernetes/website/blob/c315b7c4ff95a2967e21efa395742d9ce8b7ab2d/content/en/docs/reference/access-authn-authz/validating-admission-policy.md#L12),
  [mutating](https://github.com/kubernetes/website/blob/c315b7c4ff95a2967e21efa395742d9ce8b7ab2d/content/en/docs/reference/command-line-tools-reference/feature-gates/MutatingAdmissionPolicy.md#L8-L19)).
  Kyverno would then be for what those cannot do: image signatures,
  generated objects and reports. And OPA Gatekeeper, for those who run
  it already?
- **How to sign.** cosign without keys writes a certificate naming the
  repository and the workflow
  ([Fulcio](https://github.com/sigstore/fulcio/blob/a804507cf0b2b7fa39975465da034caf4a0d32e3/config/identity/config.yaml#L299-L322))
  into Sigstore's public transparency log, for good
  ([cosign](https://github.com/sigstore/cosign/blob/0958676c7dda55b65384b38942fa787780d22e15/README.md#L95-L100)),
  which matters while the repository is private. GitHub's artifact
  attestations in a private repository use GitHub's Sigstore instance,
  which has no transparency log
  ([GitHub](https://github.com/github/docs/blob/2304d40f5228d27e67254131817638a885e00c96/content/actions/concepts/security/artifact-attestations.md#L30));
  which plans offer them is to be checked.
- **Which policies come with meshi**, and whether they start in audit
  mode or enforce.
- **No generated Secrets.** Copying Secrets with a policy needs
  Kyverno's background controller to be allowed Secrets, which its
  defaults leave out
  ([Kyverno](https://github.com/kyverno/website/blob/82cc3559cdfb6637cbfeaf2a41c92920af99df42/src/content/docs/docs/installation/customization.md#L269)), and
  spreads copies of them; meshi's policies make none.

### Roles of one binary

meshi is one binary, and stays one: the controllers, the API and the UI
in one process ([design](design.md#principles)). That is right for
SQLite, where the store lives inside that process, and for whoever runs
meshi from a package or in one container. On Kubernetes the replicas
already divide the work: every replica serves the API and the UI, and
only the leader runs the controllers.

The idea, now that [PostgreSQL](#soon-a-database-instead-of-kubernetes)
gives several processes one store without Kubernetes: a flag such as
`--components=api,controllers` (every part by default) picks the parts a
process runs, and the chart may then deploy the API and the controllers
apart. What that would buy:

- **Credentials away from the API.** ISP credentials and SSH private
  keys are used only by the controllers. A process that answers
  requests from outside need not read them, and with
  [Vault](#then-secrets-in-vault) only the controllers' role would.
- **Long operations apart from requests.** Inspections, rescue boots
  and installs over SSH cannot slow or take down the process that
  serves people.
- **Scaling apart.** API replicas by traffic, controllers by the size of
  the fleet and the ISPs' rate limits; later perhaps the account sync
  and the host operations each with a lease of their own.

What it would not buy: the UI is static files, and serving them apart
from the API adds a second origin and versions that can differ, for
nothing. Cluster API's own providers already run in deployments of
their own ([step 2](#step-2-provisioning)).

Not planned before there is a need for it. Until then, what keeps it
possible:

- **The store is the only channel.** The API asks for an operation by
  writing an object, and the controllers find it there
  ([principles](design.md#principles)); nothing passes between them in
  memory. Work that must run once runs as the leader's runnables, so
  that it already works with an API in another process.
- **State in memory is per process.** Caches, the event stream and the
  rate limits are kept by each replica, which works with any number of
  processes already, the limits counting per process.
- **What is left to change.** To show an account's public key, the API
  reads the Secret with the SSH private key and derives the key from it.
  A split that keeps secrets from the API needs the public key kept
  apart, in the account's status or in a Secret of its own. The sign-in
  secrets (the keyring, local users' credentials) stay with the API,
  which needs them.

### Servers from the ISP

Today meshi creates and orders no servers: they come from you, and
meshi finds them at the next sync. The idea: meshi orders, creates,
deletes and cancels servers through the ISP's API where it allows that.
ump's library makes the calls, as it does for rescue systems and
installs, and ump's command line offers the same.

- **Cloud servers**: created and deleted on Hetzner Cloud, and with
  [step 3](#step-3-more-providers) on DigitalOcean, Linode, Vultr and
  OVHcloud's Public Cloud; AWS EC2 and GCP once ump has their providers.
- **Bare metal**, where the API sells it: Hetzner Robot (new servers
  and the server auction), OVHcloud's dedicated servers, Vultr bare
  metal, Scaleway Elastic Metal. An order can take hours or days; a
  cancellation ends with the term the ISP bills.
- **Where it leads**: a new server comes into the inventory through
  acquisition and may wait there ready to install. Cluster API's
  machines, and the cluster autoscaler, may then add servers beyond the
  inventory ("Servers on demand" in [step 2](#step-2-provisioning)).

What it needs before it is built:

- **Money**: a limit per account (a number of servers, a sum a month),
  a permission of its own for ordering, and perhaps a second person's
  approval.
- **Never twice**: an order or a create goes out once, also when meshi
  stops midway; the ISP's order or server ID is recorded first.
- **Nothing lost by accident**: deleting a cloud server, or cancelling
  a dedicated one, loses its disks. The rules for the disks hold: a
  decision covers what is on them, and a server left alone stays.
- **Audit**: every order, create, delete and cancellation is in the
  audit log, with its price.

Later; not specified yet.

## See also

- [Design](design.md): how step 1 is built.
- [Cluster API](cluster-api.md#step-2-a-cluster-from-the-inventory-planned):
  the step 2 flow, the sketches of a cluster, and the details and
  sources behind this plan.
- [Authentication](authentication.md) and [security](security.md):
  sign-in, roles, and what protects them.
- [Concepts](concepts.md#step-2-hosts-for-clusters): what step 2 means
  for the inventory today.
- [Multi-cluster inventory](multi-cluster-inventory.md): the problem,
  the options and what steps 1 and 2 keep open.
- [ump](https://github.com/ofzhur/ump): the library meshi uses for
  every ISP, and its own roadmap.
