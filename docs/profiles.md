<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# OS profiles

An OS profile says what a server becomes when its operating system is
installed: the system, the disk layout, the users and their keys,
scripts that run before the first boot, the firewall, the kernel and the
network. It is one YAML file in the format of
[ump](https://ump.zhurko.de/docs/profiles/), the provisioner meshi is
built on, and whoever installs names a profile instead of answering
questions.

meshi lists two kinds of profiles and checks them: the ones ump
publishes, and your own. It installs one on a server when a person asks
for it ([installing an operating system](hosts.md#installing-an-operating-system)),
and says of each profile whether it can
([whether a profile can be installed](#whether-a-profile-can-be-installed)).

| | Published profiles | Your own |
|---|---|---|
| From | ump's storage, which meshi reads | you: the UI, the API, kubectl or GitOps |
| Kept as | files in the storage; nothing is copied into the cluster | `MeshiOSProfile` objects (`mosp`) |
| For | every host | the hosts of its namespace |
| Changed by | whoever keeps the storage | whoever holds `accounts.write` in the namespace (`admin`), or may write `meshiosprofiles` in Kubernetes |
| Read with | `inventory.read` | `inventory.read` in the namespace |

The page **OS profiles** of the UI shows both
([web UI](ui.md#os-profiles)), and the API has them under
`/api/v1/osprofile-catalogue` and `/api/v1/osprofiles`
([API](api.md#os-profiles)).

## Published profiles

meshi offers these seven itself, in this order:

| Profile | System |
|---|---|
| `ubuntu-26.04` | Ubuntu 26.04 |
| `ubuntu-24.04` | Ubuntu 24.04 |
| `debian-13` | Debian 13 |
| `debian-12` | Debian 12 |
| `nixos-25.11` | NixOS 25.11 |
| `archlinux` | Arch Linux |
| `talos-1.15` | [Talos](#talos) 1.15, the system for Kubernetes |

Everything else the storage publishes, such as `ubuntu-22.04`,
`talos-1.14` or the FreeBSD ones, is listed as well, under "Other
published profiles". Those are ump's, and meshi does not offer them
itself; nothing is refused for being there.

A published profile sets a server up like this, unless its description
says otherwise. [Talos](#talos) is another matter:

- The administrator is the user `ump`, with sudo and no password. It
  logs in with the SSH key of the host's account: the key the account
  names, or the one meshi made for it ([SSH
  inspection](accounts.md#ssh-inspection)).
- Nobody logs in as root over SSH.
- The firewall lets in ICMP and SSH and nothing else.
- All disks form one linear volume group, without redundancy.
- IPv6 and the mitigations of CPU vulnerabilities are switched off
  (`kernel.ipv6`, `kernel.mitigations`). A profile of your own can turn
  them on.

Read a profile before you use it: **View** shows the file as the
storage has it, its comments included.

After an install, meshi logs in to the server as the profile's
administrator (`ump` for the published profiles), on port 22, with the
account's key only. That user is not `root`, so what only `root` reads
stays empty in later inspections, such as the machine's serial numbers
and UUID.

### Talos

Talos runs Kubernetes and nothing else. It has no SSH, no shell and no
users: `talosctl` asks and changes it over its own API, on port 50000. So
its profile has the version and the disk and nothing more. Everything
else is in the **machine configuration**, a file for one kind of machine,
control plane or worker, that you give with each install:

```console
$ talosctl gen config example https://203.0.113.10:6443
```

This writes `controlplane.yaml`, `worker.yaml` and `talosconfig`. The
first two are machine configurations. `talosconfig` is your key to the
machines: keep it, meshi does not need it and refuses it.

- **The file holds the cluster's secrets**, that of a control plane all
  of them. It belongs in no profile, which everyone who may read the
  inventory reads whole. meshi keeps it only until the install has ended
  ([security](security.md#the-machine-configuration-of-talos)).
- **It goes with one install.** meshi remembers no file for the next one:
  give it again. [The API](api.md#hosts) takes it as `machineConfig`.
- **One disk.** Talos goes on one disk, whole. With the published
  profile that is the disk that the [decision about the
  disks](hosts.md#what-happens-to-a-servers-disks) gives to the system, or the
  server's first one of at least 4 GiB when all of them are erased. It
  cannot go into existing partitions.
- **The host's name** is that of the install, and a file that names
  another is refused.
- **The network**: ump writes the server's address into the
  configuration, unless the file sets up the network itself. Where it
  does, and does not name the server's address, say that this is right
  (`networkFromConfig`). At Hetzner Cloud nothing is written: Talos asks
  the provider there.
- **The storage** must be reached over `https`, or at a private address:
  the installer that gets the file comes from there.

ump's [description of
Talos](https://ump.zhurko.de/docs/talos/) has the way
from an empty folder to a node that is ready.

### The storage

ump's storage is a web folder that holds the profiles, the named entries
they use, the images and the installer. meshi reads the list, the
profiles and the named entries; a server that ump installs fetches the
images and the installer from the same place.

- The default is ump's own, `https://ump.zhurko.de/dl`.
- To use another, set `ump.storage` in the chart (`--ump-storage`), an
  `http` or `https` URL. It must be readable without credentials, as the
  servers have none, so meshi does not start with a URL that holds an
  `@`, as one with a user or a password does, nor with one that has a `?`
  or a `#`.
- Talos is not installed from an `http` one, but for one at a private
  address.
- A mirror holds the same files under the same paths:
  `profiles/index.json`, a `profiles/<name>.yaml` per profile, and the
  files of named entries (`layouts.yaml`, `users.yaml`, `userdata.yaml`,
  `firewalls.yaml`, `networks.yaml`) beside them. Its own profiles with
  other names are listed under "Other published profiles". meshi reads an
  index of at most 1 MiB, a file of named entries of at most 256 KiB,
  without YAML aliases and without a repeated key, and a profile within
  [the limits](#limits) of your own.

Whoever can change the storage decides what the published profiles say.
Use ump's or a mirror that you control
([security](security.md#the-url-setting-and-outbound-requests)).

An install needs more of the storage than the list does: ump's rescue
image of the version `--ump-rescue-version` names (`ump.rescueVersion` in
the chart; empty: the one this meshi was built with), the installer, and
`install/capabilities.json`, which says what the installer can do. How
new the installer in a storage of your own must be depends on the
install:

| Install | Installer of |
|---|---|
| any | ump v0.11.1 or newer |
| one that [keeps the data](hosts.md#keeping-the-data) | ump v0.12.0 or newer |
| [Talos](#talos) | ump v0.14.0 or newer, and ump's image of that Talos beside it |

An older one is refused before the server is touched, with a message that
says what to publish (`the installer in ump's storage is too old for this:
...`). The server fetches the image and the installer from there itself, so
it must reach the storage too.

meshi reads the storage when someone lists the published profiles or
looks at one, and when it checks a profile of your own. Each replica
keeps what it read for an hour; of the profiles it keeps the 64 asked for
last. When a reading fails, the last good list stays, with the error
above it, and the storage is asked again after a minute at the earliest.

| What the storage has | What meshi lists |
|---|---|
| an index (`profiles/index.json`) | the profiles of the index |
| no index (`404` or `403`) | the list meshi's ump was built with; the UI says so (`builtin` in the API) |
| no answer, or an index that is none | the last list it read, or none, and the error |

### A storage newer than meshi

ump may publish something that the ump in your meshi does not know yet.
A newer meshi may. Until then:

| What is new in the storage | What you see |
|---|---|
| a profile for a kind of system this ump does not know | The list shows the profile with the reason: "this meshi's ump does not know the family ...". |
| a profile that needs something this ump does not know | The list shows the profile with the reason: "this meshi's ump does not know what ... needs (...); a newer meshi may". |
| a profile with a field this ump does not know | The list shows it as any other, since the index does not hold the fields. **View** says "this meshi's ump does not know the field ..." in place of the file. |
| a field or a value this ump does not know in a file of named entries | A meshi that read the entries before works on with that copy until it restarts. One that has none cannot check the profiles of your own that name entries, whichever file they are in: they are `Unknown`, with the reason `StorageUnavailable` and a message that names the file and the field. Upgrade meshi, or write the entries out in your profiles. |

The other published profiles, and those of your own that name no
entries, work as before.

## Profiles of your own

A profile of your own is a `MeshiOSProfile`: the YAML of one ump profile
in `spec.yaml`. The object's name is the profile's name.

```yaml
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: MeshiOSProfile
metadata:
  name: web
  namespace: default
spec:
  yaml: |
    description: Debian 13 for the web servers
    os: debian-13
    disks: lvm-linear
    users:
      - ump
      - name: deploy
        groups: [adm]
        keys:
          - ssh-ed25519 AAAA... deploy@example.com   # the whole public key line
    userdata: [debian]
    firewall: {policy: drop, allow: [icmp, ssh, tcp/80, tcp/443]}
    network:
      rename: true
```

```console
$ kubectl apply -f web.yaml
$ kubectl get mosp
NAME   OS          VALID   AGE
web    debian-13   True    5s
```

In the UI, **New profile** starts from a published profile, with its
comments, or from an empty one, and **Check** shows what ump says of the
text before you save it ([web UI](ui.md#os-profiles)).

What to know when you write one:

- **The fields** are ump's. [Its
  description](https://ump.zhurko.de/docs/profiles/) has every one;
  `os`, `disks`, `users`, `userdata`, `firewall` and `network` are the
  ones that matter most. A field ump does not know is an error, not
  ignored.
- **Named entries**: `disks: lvm-linear`, `users: [ump]`, `userdata:
  [debian]` and `firewall: default` name entries of the storage. You can
  write each out in the profile instead; a profile that names none needs
  no storage to be checked.
- **The name**: leave `name:` out of the YAML, or give the object's
  name. `layouts`, `users`, `userdata`, `firewalls` and `networks` are
  names of ump's files and cannot name a profile.
- **The size and the form** have [limits](#limits).
- **No secrets.** Everyone who may read the inventory reads a profile
  whole, its scripts included. Put no password, token or private key
  into `userdata`: a script can fetch what it needs when it runs. A
  private key among a user's `keys` is refused, without repeating it.
- **Private networks** are not set up by meshi. `network.private` is
  accepted, so that a published profile can be copied as it is, and
  stands for no address.
- **The namespace**: a profile is for the hosts of its own namespace.
  meshi sees profiles only in the namespaces it watches
  ([installation](install.md#restricting-meshi-to-namespaces)).

### Limits

meshi reads the profiles of everyone who may write one, in one process,
so it takes less than ump's command line does. A profile beyond these
limits is refused, or `Invalid`, with a message that says which:

- at most 65536 bytes, the comments included;
- no YAML aliases (`*name`): write the entry out where it is used;
- no key twice in the same mapping, also in a section ump does not read;
- one YAML document: after it come at most a `...` and comments, and no
  further `---`. ump reads the first document only, and the rest would lie in
  the profile unread;
- the `target` expressions of a disk layout have at most 2048 bytes
  together, and no large repetitions such as `a{1000}` many times over.

They hold for published profiles too. The ones ump publishes are far
below them.

### Keys of users

The `keys` of a user are references, and meshi is not your machine: it
has no `~/.ssh` and no SSH agent. They mean this:

| Reference | In meshi |
|---|---|
| a whole public key line (`ssh-ed25519 AAAA... name`) | that key |
| `ump` | the SSH key of the host's account: its public half, which the account's card and `status.ssh` show |
| `local` | no key. The published user `ump` has `ump` and `local`, and so gets the account's key alone |
| `agent` | refused |
| a path: it starts with `~`, holds a `/` or ends in `.pub` | refused; meshi reads no files |
| any other name (a key of `ump config key`) | refused |

A user whose references give no key at all is refused too, since nobody
could log in. The comments of the published files speak of ump's command
line, where every reference works.

### Whether a profile is valid

meshi checks a profile of your own with the same code ump installs with,
and writes the answer into its condition `Valid`:

| `Valid` | Reason | Meaning |
|---|---|---|
| `True` | `Valid` | ump takes the profile |
| `False` | `Invalid` | ump does not; the message says what is wrong |
| `Unknown` | `StorageUnavailable` | the named entries could not be checked: ump's storage could not be read, or it has entries this meshi's ump [does not know](#a-storage-newer-than-meshi); the message says which. meshi tries again every minute |

It checks when the profile changes and every hour, because the named
entries in the storage may have changed. The UI shows "checking..." until
the check has read what you saved.

The UI and the API also refuse what is plainly wrong when you save
(`422`, with ump's message). kubectl and GitOps skip that: the object is
stored, and its condition says `Invalid`.

`Valid` is for display. It says that ump understands the profile, not
that your script works or that the system suits a server's hardware, and
whoever may write an object's status in Kubernetes can change it.

### Whether a profile can be installed

A profile that ump understands may still be one that meshi cannot
install: ump's installation library does not cover every system and
every layout. The API's lists say it of each profile, published and
your own: `installable`, and where it is not, the
`reason` in ump's words, such as `not covered by this version of the
installation library: FreeBSD (freebsd) installs in two steps, ...`.
Both are worked out from the profile's YAML on each request, as the
install checks it, whatever `Valid` says: a profile that ump cannot read
is not installable, with ump's message. While ump's storage cannot be
read, a profile counts as installable; the install checks it again.

`keepReason` says why the profile's system cannot take an old one's
place while [the data stays](hosts.md#keeping-the-data). Today Ubuntu
and Debian can, and it is empty for them.

meshi asks ump's installation library with stand-ins for the server, the
hostname and the key, so the answer is the same for every server. A
Talos profile counts as installable, though each install needs a
[machine configuration](#talos). What depends on one server is checked
when it is installed:

- a profile for another architecture than the server's is refused at
  once (`the profile published/debian-13 is for arm64, and worker-07 is
  amd64`);
- a disk layout that does not fit the server's disks is found only in
  ump's rescue system, right before the first write: nothing is written,
  and the server starts its old system again.

## See also

- [Troubleshooting](troubleshooting.md#os-profiles): published profiles
  that do not show, a profile that is not valid
- [The resource reference](reference.md#meshiosprofile): every field
- [Security](security.md#os-profiles): who decides what a profile holds
- [ump's profiles](https://ump.zhurko.de/docs/profiles/): every field of
  a profile, with examples
