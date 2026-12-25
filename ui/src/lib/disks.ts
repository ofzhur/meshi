// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What is on a server's disks (docs/hosts.md, "What is on the disks"):
// the words for it, and the bars and the table of the host page. Names
// and labels come from the server: they are shown as text, apart from
// meshi's own words.

import { DISKS_WORDS, type DiskGroup, type DisksFrom, type DisksWord, type DiskSurvey, type DiskThing, type Host, type SurveyDisk, type SurveyNote } from '../api/types';
import type { Tone } from '../components/ui/tones';
import { plural } from './format';

/** The five words, and what each of them means. */
const WORDS: Record<DisksWord, { label: string; tone: Tone; help: string }> = {
  'has-data': {
    label: 'has data',
    tone: 'info',
    help: 'Something is on the disks that an operating system alone does not put there',
  },
  'cannot-tell': {
    label: 'cannot tell',
    tone: 'warning',
    help: 'Something is on the disks that could not be read, such as a locked volume. It may be data',
  },
  'old-system': {
    label: 'old system only',
    tone: 'neutral',
    help: 'An operating system is on the disks, and nothing that looks like data',
  },
  blank: {
    label: 'looks empty',
    tone: 'success',
    help: 'No partitions, no file systems, and every place that was read holds zeros',
  },
  'not-looked': {
    label: 'not looked at',
    tone: 'neutral',
    help: 'meshi does not know what is on the disks',
  },
};

/** The values of the hosts list's filter "Disks": the words, and decide for the hosts that wait for a decision. */
export const DISKS_FILTERS = [...DISKS_WORDS, 'decide'] as const;

/** What the filter decide says. */
export const DECIDE_LABEL = 'waits for a decision about its disks';

/** A value of the filter "Disks" as people read it. */
export function disksFilterLabel(value: string): string {
  return value === 'decide' ? DECIDE_LABEL : disksWordLabel(value);
}

/** The hosts that wait for a decision about their disks, as a link to the hosts list. */
export function decideQuery(namespace?: string): string {
  return `/?${[namespace ? `namespace=${encodeURIComponent(namespace)}` : '', 'disks=decide'].filter(Boolean).join('&')}`;
}

/** A word as people read it. */
export function disksWordLabel(word: string): string {
  return WORDS[word as DisksWord]?.label ?? word;
}

export function disksWordTone(word: string): Tone {
  return WORDS[word as DisksWord]?.tone ?? 'neutral';
}

export function disksWordHelp(word: string): string {
  return WORDS[word as DisksWord]?.help ?? '';
}

/**
 * What changes when another look or another decision is known of a
 * host's disks, or another thing is said of an install with it: the key of what
 * GET …/disks answered. null for a host of which nothing is known, which asks
 * nothing.
 */
export function disksVersion(host: Pick<Host, 'disks'>): string | null {
  const d = host.disks;
  if (!d) return null;
  return [d.at ?? '', d.reason, d.decision, d.decidedAt ?? '', d.free?.reason ?? '', d.free?.message ?? ''].join('|');
}

/** Where a look was made from: "while running". */
export function lookedFrom(from: DisksFrom): string {
  if (from === 'running') return 'while running';
  return from === 'rescue' ? 'from the rescue system' : '';
}

/** How long a system has been running: "214 days", "3 hours"; "" below a minute. */
export function formatUptime(seconds: number): string {
  if (seconds >= 2 * 86_400) return plural(Math.floor(seconds / 86_400), 'day');
  if (seconds >= 2 * 3600) return plural(Math.floor(seconds / 3600), 'hour');
  return seconds >= 60 ? plural(Math.floor(seconds / 60), 'minute') : '';
}

const DISK_KINDS: Record<string, string> = {
  nvme: 'NVMe',
  ssd: 'SSD',
  hdd: 'HDD',
  volume: 'Volume',
  usb: 'USB disk',
  virtual: 'Virtual disk',
  'raid-controller': 'RAID controller',
};

export function diskKindLabel(kind: string): string {
  return DISK_KINDS[kind] ?? kind;
}

/** What a disk is told apart by, as it stands on its label: surveys keep serial numbers in small letters. */
export function diskSerial(d: SurveyDisk): string {
  if (!d.id) return '';
  return d.id.kind.startsWith('serial-') ? d.id.value.toUpperCase() : d.id.value;
}

/** The most pieces a bar has: smaller ones share one. */
const MAX_PIECES = 8;

/** Less than this of a disk without a partition is no piece of its own: partitions do not fill a disk to the last block. */
const MIN_GAP = 0.01;

/** A piece of a disk's bar. */
export interface Piece {
  key: string;
  /** How much of the bar it takes. */
  share: number;
  /** The role of the thing, "free" for what nothing lies on, "more" for the pieces that found no room. */
  role: string;
  /** Its name as the server has it; "" when meshi's words say it all. */
  name: string;
  /** The volume group it belongs to, on the first of its pieces in a bar. */
  group: string;
  /** In bytes; -1 when it is not known. */
  used: number;
  size: number;
  /** An array that keeps all of it on every disk. */
  mirrored: boolean;
  /** An earlier bar shows it already: this is its mirror, or more of it. */
  again: boolean;
  /** How many pieces "more" stands for. */
  count: number;
}

/**
 * The bars of a survey by the keys of its disks: what lies on each disk
 * in its order there. A volume group does not say where on its disks a
 * volume lies: the bar gives every volume its part of the group's size.
 */
export function diskBars(survey: DiskSurvey): Map<string, Piece[]> {
  const above = new Map<string, DiskThing[]>();
  for (const t of survey.things) {
    for (const on of t.on) above.set(on, [...(above.get(on) ?? []), t]);
  }
  const systems = new Map(survey.systems.map((s) => [s.root, s.name]));
  const shown = new Set<string>();
  const bars = new Map<string, Piece[]>();
  for (const disk of survey.disks) {
    const here = new Set<string>();
    const groups = new Set<string>();

    const piece = (t: DiskThing, share: number): Piece => {
      const array = t.kind === 'array' ? survey.groups.find((g) => g.kind === 'md' && g.members.includes(t.key)) : undefined;
      const vg = t.kind === 'volume' ? volumeGroup(survey.groups, t) : undefined;
      const first = vg !== undefined && !groups.has(vg.name);
      if (vg) groups.add(vg.name);
      const again = shown.has(t.key);
      shown.add(t.key);
      return {
        key: t.key,
        share,
        role: t.role,
        name: pieceName(t, systems.get(t.key), vg),
        group: first ? vg.name : '',
        used: t.used,
        size: t.size,
        mirrored: array?.level === 'raid1' && t.on.length > 1,
        again,
        count: 1,
      };
    };

    // What lies on a thing, each thing once: no answer of a server makes this go round.
    const fill = (t: DiskThing, share: number): Piece[] => {
      if (here.has(t.key)) return [];
      here.add(t.key);
      const on = (above.get(t.key) ?? []).filter((o) => !here.has(o.key));
      if (t.role !== 'carrier' || on.length === 0) return [piece(t, share)];
      // A group names what lies below its physical volumes too: its free space is in these alone.
      const vg = t.holds === 'LVM2_member' ? survey.groups.find((g) => g.kind === 'lvm' && g.members.includes(t.key)) : undefined;
      const free = vg && vg.free > 0 && vg.size > 0 ? Math.round(vg.free * Math.min(1, t.size / vg.size)) : 0;
      const weights = on.map((o) => Math.max(0, o.size) / Math.max(1, o.on.length));
      const total = weights.reduce((n, w) => n + w, free);
      if (total <= 0) return on.flatMap((o) => fill(o, share / on.length));
      const pieces = on.flatMap((o, i) => fill(o, (share * (weights[i] ?? 0)) / total));
      if (free > 0) pieces.push(freePiece(`free-${t.key}`, (share * free) / total, free));
      return pieces;
    };

    const direct = [...(above.get(disk.key) ?? [])].sort((a, b) => a.start - b.start);
    const pieces: Piece[] = [];
    let end = 0;
    const gap = (until: number) => {
      const size = until - end;
      if (disk.size > 0 && size / disk.size >= MIN_GAP) pieces.push(freePiece(`free-${end}`, size / disk.size, size));
    };
    for (const t of direct) {
      gap(t.start);
      pieces.push(...fill(t, disk.size > 0 ? t.size / disk.size : 1 / direct.length));
      end = Math.max(end, t.start + t.size);
    }
    if (direct.length > 0) gap(disk.size);
    bars.set(disk.key, shorten(pieces));
  }
  return bars;
}

function freePiece(key: string, share: number, size: number): Piece {
  return { key, share, role: 'free', name: '', group: '', used: -1, size, mirrored: false, again: false, count: 1 };
}

/** The volume group a volume is in. */
function volumeGroup(groups: DiskGroup[], t: DiskThing): DiskGroup | undefined {
  return groups.find((g) => g.kind === 'lvm' && g.members.includes(t.key));
}

/** What a piece is called: a system by its name, a volume without its group's, a file system by its label or its place. */
function pieceName(t: DiskThing, system: string | undefined, vg: DiskGroup | undefined): string {
  if (t.role === 'system') return system ?? t.name;
  if (t.role === 'boot' || t.role === 'swap' || t.role === 'empty') return '';
  if (vg && t.name.startsWith(`${vg.name}/`)) return t.name.slice(vg.name.length + 1);
  if (t.kind === 'volume') return t.name;
  return t.label || t.at[0] || t.name;
}

/** Puts the smallest pieces together when there are too many to tell apart. */
function shorten(pieces: Piece[]): Piece[] {
  if (pieces.length <= MAX_PIECES) return pieces;
  const large = new Set(
    [...pieces]
      .sort((a, b) => b.share - a.share)
      .slice(0, MAX_PIECES - 1)
      .map((p) => p.key),
  );
  const rest = pieces.filter((p) => !large.has(p.key));
  const more: Piece = {
    ...freePiece('more', rest.reduce((n, p) => n + p.share, 0), rest.reduce((n, p) => n + Math.max(0, p.size), 0)),
    role: 'more',
    count: rest.length,
  };
  const out = pieces.filter((p) => large.has(p.key));
  // Free space stays last.
  const at = out.at(-1)?.role === 'free' ? out.length - 1 : out.length;
  return [...out.slice(0, at), more, ...out.slice(at)];
}

/** A line of the table of everything that was found. */
export interface ThingRow {
  thing: DiskThing;
  /** The disks it lies on, also through arrays and volume groups. */
  disks: SurveyDisk[];
  /** The array or volume group that it is a part of; "" for none. */
  partOf: string;
  /** The names of what it needs elsewhere. */
  needs: string[];
}

export function thingRows(survey: DiskSurvey): ThingRow[] {
  const things = new Map(survey.things.map((t) => [t.key, t]));
  const disksOf = (t: DiskThing): SurveyDisk[] => {
    const seen = new Set<string>();
    const todo = [...t.on];
    for (let key = todo.pop(); key !== undefined; key = todo.pop()) {
      if (seen.has(key)) continue;
      seen.add(key);
      todo.push(...(things.get(key)?.on ?? []));
    }
    return survey.disks.filter((d) => seen.has(d.key));
  };
  const nameOf = (key: string) => things.get(key)?.name ?? survey.disks.find((d) => d.key === key)?.name ?? '';
  return survey.things.map((thing) => ({
    thing,
    disks: disksOf(thing),
    partOf: partOf(survey.groups, thing),
    needs: thing.needs.map(nameOf).filter(Boolean),
  }));
}

/** A volume group lists what lies below its physical volumes too: what is in the thing says which group is its own. */
function partOf(groups: DiskGroup[], t: DiskThing): string {
  const kind = t.holds === 'linux_raid_member' ? 'md' : t.holds === 'LVM2_member' ? 'lvm' : '';
  return groups.find((g) => g.kind === kind && g.members.includes(t.key))?.name ?? '';
}

const HOLDS: Record<string, string> = {
  '': 'nothing',
  bytes: 'bytes nobody knows',
  swap: 'swap space',
  crypto_LUKS: 'encrypted (LUKS)',
  linux_raid_member: 'part of an array',
  LVM2_member: 'part of a volume group',
  zfs_member: 'part of a ZFS pool',
  ceph_bluestore: 'Ceph storage',
};

/** What is in a thing in meshi's words; null for a file system, which its own name says. */
export function holdsText(holds: string): string | null {
  // The server names the file system: "constructor" is in every object.
  return Object.hasOwn(HOLDS, holds) ? (HOLDS[holds] ?? null) : null;
}

const THING_KINDS: Record<string, string> = {
  partition: 'partition',
  array: 'array',
  volume: 'volume',
  container: 'opened container',
  snapshot: 'snapshot',
  'whole-disk': 'the whole disk',
};

export function thingKindLabel(kind: string): string {
  return THING_KINDS[kind] ?? kind;
}

/** The notes that say what could not be told; the others say what is odd. */
const CANNOT_TELL = new Set(['limit', 'locked', 'bytes', 'unread', 'closed', 'tool', 'unlisted', 'used']);

export function isCannotTell(note: SurveyNote): boolean {
  return CANNOT_TELL.has(note.code);
}
