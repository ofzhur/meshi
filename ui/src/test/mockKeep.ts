// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Keeping the data and replacing the system, as the mock API plans it
// (mockDisks.ts): a small stand-in for the way keep of ump's pkg/disks,
// with ump's words. What ump reads from the old system's fstab the
// recorded looks do not have: what is mounted, and LOCKED_AT, stand for
// it.

import type { DiskItem, DiskMount, DiskPlan, DiskSurvey, DiskThing, DiskWishKeep, SurveyNote } from '../api/types';
import { disksOfThing } from '../lib/decision';
import { formatDiskSize } from '../lib/format';

/** Where the old system has the locked volume of the recorded server, as its fstab says. */
const LOCKED_AT: Record<string, string> = { 'data/vault': '/srv/vault' };

/** The folders whose volume the new system sets aside. */
const ASIDE = ['/var', '/var/lib', '/var/cache'];

/** The file systems that ump makes. */
const FORMATS = ['ext2', 'ext3', 'ext4', 'xfs', 'btrfs', 'vfat'];

/** Why there is no old system to replace, as ump words it from the notes of the look. */
function noSystem(survey: DiskSurvey): string {
  for (const n of survey.notes) {
    if (n.code === 'tool') return `the survey could not read the old system (it looked from a system that lacks a program for that: ${n.text})`;
    if (n.code === 'unread' || n.code === 'limit' || n.code === 'unlisted') return `the survey could not read the old system (${n.text})`;
    if (n.code === 'locked') return `no old system was found; ${n.text}`;
  }
  return 'no old system was found';
}

/** Where the old system mounts a thing; "" for nowhere. */
const placeOf = (t: DiskThing) => t.at[0] ?? LOCKED_AT[t.name] ?? '';

/**
 * Fills a plan of the way keep. item makes the item of a thing as every
 * way lists it, and listed says whether a decision lists it at all.
 */
export function planKeep(survey: DiskSurvey, keep: DiskWishKeep, plan: DiskPlan, item: (t: DiskThing) => DiskItem, listed: (t: DiskThing) => boolean): void {
  const problem = (field: string, key: string, text: string) => plan.problems.push({ field, key, text });
  const things = new Map(survey.things.map((t) => [t.key, t]));
  const systems = survey.systems.filter((s) => things.has(s.root) && (keep.root === '' || s.root === keep.root));
  const root = things.get(systems[0]?.root ?? '');
  if (!root) return void problem(keep.root ? 'keep.root' : 'way', keep.root, noSystem(survey));
  if (systems.length > 1) return void problem('keep.root', '', `${systems.length === 2 ? 'two' : systems.length} old systems: pick the one to replace`);
  const loader = survey.things.filter((t) => t.kind === 'partition' && t.role === 'boot' && ['vfat', 'bytes'].includes(t.holds));
  if (loader.length === 0) {
    return void problem('way', '', 'the server starts with UEFI, and no EFI system partition was found: the new system could not start without other partitions');
  }
  const goes = new Map<string, string>(survey.things.filter((t) => placeOf(t) === '/boot').map((t) => [t.key, '/boot']));
  keep.format.forEach((k, i) => {
    const t = things.get(k);
    const field = `keep.format[${i}]`;
    if (!t) problem(field, '', `nothing on the server has the key "${k}"`);
    else if (t.role === 'closed') problem(field, k, `${t.name} is encrypted or not active: ump does not format it`);
    else if (!placeOf(t)) problem(field, k, `the old system does not mount ${t.name}: ump formats only what it mounts`);
    else if (placeOf(t) === '/boot/efi') problem(field, k, `${t.name} is an EFI system partition, which ump never formats`);
    else goes.set(k, placeOf(t));
  });
  if (plan.problems.length > 0) return;

  const own: SurveyNote[] = [];
  const mountsOf = (t: DiskThing): DiskMount[] => {
    const was = placeOf(t);
    if (!was) return [];
    const aside = ASIDE.includes(was);
    const at = aside ? `${was}.old` : was;
    const closed = t.role === 'closed';
    if (aside) own.push({ code: 'moved', key: t.key, text: `${was} is on a volume of its own: it stays and is found at ${at}` });
    if (closed) {
      own.push({
        code: 'locked',
        key: t.key,
        text: `${t.name} is encrypted, and the old system asks for its passphrase: it stays locked, and is mounted at ${at} once somebody opens it`,
      });
    }
    return [{ at, was: aside ? was : '', needs: closed ? 'unlock' : '' }];
  };
  for (const t of survey.things) {
    if (!listed(t)) continue;
    const it = item(t);
    if (t === root) {
      it.at = '/';
      if (keep.keepRoot) plan.stays.push({ ...it, text: `${it.text}; its files go to /old-root-DATE` });
      else plan.gone.push(it);
    } else if (goes.has(t.key)) plan.gone.push({ ...it, at: goes.get(t.key) ?? '' });
    else if (disksOfThing(survey, t.key).length === 0) {
      // nobody can tell which disk it is on
      plan.gone.push({ ...it, text: `${it.text}; where it lies is not known: it is lost if that is replaced or formatted` });
      own.push({ code: 'disk', key: t.key, text: `Nobody can tell where ${t.name} lies: it is lost if that is replaced or formatted` });
    } else {
      const mounts = mountsOf(t);
      plan.stays.push({ ...it, mounts, canErase: mounts.length === 1 && mounts[0]?.at !== '/boot/efi' && !it.closed && FORMATS.includes(t.holds) });
    }
  }
  const written = new Set([root.key, ...goes.keys()].flatMap((k) => disksOfThing(survey, k)));
  plan.disks = survey.disks.map((d) => ({
    key: d.key,
    use: written.has(d.key) ? 'system' : 'leave',
    text: written.has(d.key) ? 'the old root is formatted; the other partitions stay' : 'stays as it is',
  }));
  const folders = root.folders.filter((f) => f.data);
  plan.warnings = [
    { code: 'no-backup', key: '', text: 'Keeping data is no backup' },
    ...(keep.keepRoot
      ? [{ code: 'room', key: root.key, text: roomOf(root) }]
      : folders.map((f) => ({ code: 'lost', key: root.key, text: `${f.path} (${formatDiskSize(f.size)}) is on the old root and is lost with it` }))),
    ...own,
  ];
}

/** ump's words on the room the new system needs beside the old one's files, where the image's size is not known. */
function roomOf(root: DiskThing): string {
  const free = root.size - root.used;
  const needs = "The old system's files stay in the root, and the new system needs its own size and 1.1 GB of its room";
  return free < 1 << 30 ? `${needs}: only ${formatDiskSize(free)} are free, and the installer refuses that` : `${needs}; ${formatDiskSize(free)} are free`;
}
