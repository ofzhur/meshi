// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The OS profiles of the mock API (mockApi.ts): the list ump's storage
// publishes with the file of each, and the profiles of your own.

import { http, HttpResponse } from 'msw';
import type { OSProfile, OSProfileCatalogue, OSProfileCreate, Permission, PublishedProfile } from '../api/types';
import { apiError, type Caller } from './mockAuth';

export interface MockProfiles {
  own: OSProfile[];
  catalogue: OSProfileCatalogue;
  /** The files of the storage, by profile name. */
  files: Record<string, string>;
  /** Why this meshi's ump cannot read a file, by profile name. */
  unreadable: Record<string, string>;
}

/** As ump: which systems cannot take an old one's place while the data stays, by the beginning of the os. */
const NO_KEEP: [string, string][] = [
  ['archlinux', 'Arch Linux'],
  ['cachyos', 'CachyOS'],
  ['freebsd', 'FreeBSD'],
  ['nixos', 'NixOS'],
  ['talos', 'Talos'],
];

const keepReason = (os: string) => {
  const name = NO_KEEP.find(([start]) => os.startsWith(start))?.[1];
  return name ? `${name} cannot be put into existing partitions yet: choose disk by disk` : '';
};

const published = (name: string, offered: boolean, extra: Partial<PublishedProfile> = {}): PublishedProfile => ({
  source: 'published',
  name,
  os: name,
  family: 'image',
  archs: ['amd64', 'arm64'],
  description: `${name} on every disk as one linear volume group; the sudo user ump with your keys.`,
  offered,
  problem: '',
  installable: true,
  reason: '',
  keepReason: keepReason(name),
  ...extra,
});

/** A published file: its comments are what "New from this" must keep. */
const file = (name: string) => `# The profile for ${name}: every field is described in docs/profiles.md.
name: ${name}
description: ${name} on every disk as one linear volume group; the sudo user ump with your keys.

os: ${name}

# a layout from layouts.yaml (lvm-linear, zfs), or an inline one
disks: lvm-linear

users: [ump]            # named users from users.yaml, or inline ones:
  # - name: ops
  #   keys: [ump]

firewall: default
`;

/** As ump writes the profile web below, with inline entries. */
const WEB = `description: Debian 13 for the web servers
os: debian-13
disks: lvm-raid1
users:
  - name: ops
    sudo: true
    keys: [ump]
`;

/** As ump writes it, shortened: Talos on one disk, with a layout that stands in the profile. */
const TALOS = `# The profile for Talos 1.15, the system for Kubernetes: no SSH and no users.
name: talos-1.15
description: Talos 1.15, the system for Kubernetes, on one disk; no SSH and no users. Each installation needs a machine configuration.

os: talos-1.15

disks:
  parts:
    - {type: image, target: [first], size: all}
`;

const TALOS_PROBLEM = "this meshi's ump does not know the family talos of talos-1.14; a newer meshi may";

/** As ump's installation library refuses FreeBSD (ErrNotCovered). */
const FREEBSD_REASON =
  'not covered by this version of the installation library: FreeBSD (freebsd-15.1) installs in two steps, through the UMP FreeBSD rescue system the first step writes to the disks; ump server reinstall does that';

const own = (namespace: string, name: string, valid: OSProfile['valid'], extra: Partial<OSProfile> = {}): OSProfile => ({
  source: 'own',
  namespace,
  name,
  yaml: WEB,
  os: 'debian-13',
  family: 'image',
  archs: ['amd64', 'arm64'],
  description: 'Debian 13 for the web servers',
  valid,
  checked: true,
  // As the API: one that ump does not take cannot be installed.
  installable: valid.status === 'True',
  reason: valid.status === 'True' ? '' : valid.message,
  keepReason: keepReason(extra.os ?? 'debian-13'),
  ...extra,
});

/**
 * Profiles in each state: web is valid, db is not, edge (in lab) waits
 * for the storage, fresh is not checked yet, and arch is for amd64 only.
 * The storage publishes offered profiles, a FreeBSD, one for amd64 only,
 * talos-1.15, and talos-1.14, which meshi's ump does not know.
 */
export function createMockProfiles(): MockProfiles {
  const names = ['ubuntu-26.04', 'ubuntu-24.04', 'debian-13', 'archlinux', 'freebsd-15.1', 'cachyos'];
  return {
    own: [
      own('default', 'arch', { status: 'True', reason: 'Valid', message: 'ump takes the profile' }, { os: 'archlinux', archs: ['amd64'], description: '' }),
      own('default', 'db', {
        status: 'False',
        reason: 'Invalid',
        message: 'profile db: user dba: no such user in users.yaml',
      }),
      own('default', 'fresh', { status: 'Unknown', reason: '', message: '' }, { os: '', family: '', archs: [], description: '', checked: false }),
      own('default', 'web', { status: 'True', reason: 'Valid', message: 'ump takes the profile' }),
      own(
        'lab',
        'edge',
        { status: 'Unknown', reason: 'StorageUnavailable', message: "ump's storage cannot be read: connection refused" },
        { archs: [] },
      ),
    ],
    catalogue: {
      storage: 'https://storage.example.com/ump',
      builtin: false,
      fetchedAt: new Date(Date.now() - 5 * 60_000).toISOString(),
      error: '',
      profiles: [
        published('ubuntu-26.04', true),
        published('ubuntu-24.04', true),
        published('debian-13', true),
        published('archlinux', true, { archs: ['amd64'] }),
        published('talos-1.15', true, {
          family: 'talos',
          description: 'Talos 1.15, the system for Kubernetes, on one disk; no SSH and no users. Each installation needs a machine configuration.',
        }),
        published('freebsd-15.1', false, { family: 'freebsd', installable: false, reason: FREEBSD_REASON }),
        published('cachyos', false, { archs: [] }),
        published('talos-1.14', false, { family: 'talos', problem: TALOS_PROBLEM, installable: false, reason: TALOS_PROBLEM }),
      ],
    },
    files: { ...Object.fromEntries(names.map((n) => [n, file(n)])), 'talos-1.15': TALOS },
    unreadable: { 'talos-1.14': "this meshi's ump does not know the field talos" },
  };
}

/** Does what the profile controller does: says that ump takes each profile it has not checked. */
export function checkMockProfiles(state: MockProfiles): void {
  for (const p of state.own) {
    if (!p.checked) Object.assign(p, summary(p.yaml), { checked: true, valid: verdict(p.yaml) });
  }
}

const field = (yaml: string, name: string) => new RegExp(`^${name}:[ \\t]*(.*)$`, 'm').exec(yaml)?.[1]?.trim() ?? '';

function summary(yaml: string): Pick<OSProfile, 'os' | 'family' | 'archs' | 'description'> {
  const os = field(yaml, 'os');
  return { os, family: os.startsWith('freebsd') ? 'freebsd' : os.startsWith('talos') ? 'talos' : 'image', archs: ['amd64', 'arm64'], description: field(yaml, 'description') };
}

/** As ump's Resolve, roughly: a user the storage does not have is one it refuses. */
function verdict(yaml: string): OSProfile['valid'] {
  return /^users: \[nobody\]/m.test(yaml)
    ? { status: 'False', reason: 'Invalid', message: 'no user nobody in users.yaml (have: ump)' }
    : { status: 'True', reason: 'Valid', message: 'ump takes the profile' };
}

/** As the API: whether meshi installs a profile, from its YAML, whatever its check found. */
function installability(yaml: string): Pick<OSProfile, 'installable' | 'reason' | 'keepReason'> {
  const v = verdict(yaml);
  return { installable: v.status === 'True', reason: v.status === 'True' ? '' : v.message, keepReason: keepReason(field(yaml, 'os')) };
}

/** The problem of a profile the API refuses, as "field: problem"; null for none. */
function refusal(name: string, yaml: string): string | null {
  if (['layouts', 'firewalls', 'networks', 'users', 'userdata'].includes(name)) return `name: "${name}" cannot name a profile`;
  if (!yaml) return 'yaml: is required: the profile, as ump writes it';
  const given = field(yaml, 'name');
  if (given && given !== name) return `yaml: name: "${given}" is not the profile's name, ${name}; leave the name out`;
  const unknown = /^(colour|talos):/m.exec(yaml);
  if (unknown) return `yaml: line 1: this meshi's ump does not know the field ${unknown[1]}; line 2: name: is fine`;
  return null;
}

/** What the profiles' handlers need of the mock API's. */
export interface MockRequests {
  accept: (request: Request) => Promise<{ denied: Response; body: unknown; caller: null } | { denied: null; body: unknown; caller: Caller }>;
  reads: (c: Caller) => (ns: string) => boolean;
  need: (c: Caller, perm: Permission, ns: string) => Response | null;
}

export function profileHandlers(api: string, state: MockProfiles, { accept, reads, need }: MockRequests) {
  const find = (ns: string, name: string) => state.own.find((p) => p.namespace === ns && p.name === name);
  const isCheck = (request: Request) => new URL(request.url).searchParams.get('dryRun') === 'true';
  const unchecked = { valid: { status: 'Unknown', reason: '', message: '' } as const, checked: false };

  return [
    http.get(`${api}/osprofiles`, async ({ request }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      const readable = reads(caller);
      const ns = new URL(request.url).searchParams.get('namespace');
      return HttpResponse.json({ items: state.own.filter((p) => readable(p.namespace) && (!ns || p.namespace === ns)) });
    }),

    http.post(`${api}/osprofiles`, async ({ request }) => {
      const { denied, body: raw, caller } = await accept(request);
      if (denied) return denied;
      const body = raw as OSProfileCreate;
      const ns = body.namespace ?? 'default';
      const no = need(caller, 'accounts.write', ns);
      if (no) return no;
      const problem = refusal(body.name, body.yaml);
      if (problem) return apiError(422, 'invalid', problem);
      if (find(ns, body.name)) return apiError(409, 'conflict', `meshiosprofile ${ns}/${body.name} already exists`);
      const p: OSProfile = { source: 'own', namespace: ns, name: body.name, yaml: body.yaml, ...summary(body.yaml), ...unchecked, ...installability(body.yaml) };
      if (isCheck(request)) return HttpResponse.json({ ...p, valid: verdict(body.yaml), checked: true });
      // As the API: what the profile is stands in its status, which the
      // controller writes.
      const stored: OSProfile = { ...p, os: '', family: '', archs: [], description: '' };
      state.own.push(stored);
      state.own.sort((a, b) => `${a.namespace}/${a.name}`.localeCompare(`${b.namespace}/${b.name}`));
      return HttpResponse.json(stored, { status: 201 });
    }),

    http.patch(`${api}/osprofiles/:ns/:name`, async ({ request, params }) => {
      const { denied, body: raw, caller } = await accept(request);
      if (denied) return denied;
      const { yaml } = raw as { yaml: string };
      const p = find(String(params.ns), String(params.name));
      if (!p || !reads(caller)(p.namespace)) return apiError(404, 'not_found', 'not found');
      const no = need(caller, 'accounts.write', p.namespace);
      if (no) return no;
      const problem = refusal(p.name, yaml);
      if (problem) return apiError(422, 'invalid', problem);
      if (isCheck(request)) return HttpResponse.json({ ...p, yaml, ...summary(yaml), valid: verdict(yaml), checked: true, ...installability(yaml) });
      Object.assign(p, { yaml, checked: false }, installability(yaml));
      return HttpResponse.json(structuredClone(p));
    }),

    http.delete(`${api}/osprofiles/:ns/:name`, async ({ request, params }) => {
      const { denied, caller } = await accept(request);
      if (denied) return denied;
      const p = find(String(params.ns), String(params.name));
      if (!p || !reads(caller)(p.namespace)) return apiError(404, 'not_found', 'not found');
      const no = need(caller, 'accounts.write', p.namespace);
      if (no) return no;
      state.own = state.own.filter((x) => x !== p);
      return new HttpResponse(null, { status: 204 });
    }),

    http.get(`${api}/osprofile-catalogue`, async ({ request }) => {
      const { denied } = await accept(request);
      return denied ?? HttpResponse.json(state.catalogue);
    }),

    http.get(`${api}/osprofile-catalogue/:name`, async ({ request, params }) => {
      const { denied } = await accept(request);
      if (denied) return denied;
      const name = String(params.name);
      if (!state.catalogue.profiles.some((p) => p.name === name)) {
        return apiError(404, 'not_found', `the storage publishes no OS profile ${name}`);
      }
      const problem = state.unreadable[name];
      if (problem) return HttpResponse.json({ source: 'published', name, yaml: '', problem });
      const yaml = state.files[name];
      if (yaml === undefined) return apiError(503, 'unavailable', `reading the OS profile ${name}: connection refused`);
      return HttpResponse.json({ source: 'published', name, yaml, problem: '' });
    }),
  ];
}
