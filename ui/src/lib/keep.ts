// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Keeping the data and replacing the system (docs/hosts.md, "Keeping the
// data"): what ump lists as gone and as staying, in the UI's three columns,
// with ump's warnings as footnotes of what they are about.

import type { DiskItem, DiskPlan, DiskSurvey, DiskWish, DiskWishKeep, PlanProblem, SurveyNote } from '../api/types';

/** Replaces the one old system there is, with nothing more formatted. */
export const KEEP_ALL: DiskWishKeep = { root: '', keepRoot: false, format: [] };

/** The wish of the way keep, as POST …/disks/plan takes it. */
export function keepWish(keep: DiskWishKeep): DiskWish {
  return { way: 'keep', allow: 'listed', keep: { ...keep, format: [...keep.format].sort() } };
}

/** ump's words on a root that lies on several disks: only its files can be kept, not the root formatted. */
const KEEP_THE_FILES = /Keep the old system's files, or choose disk by disk$/;

/** Whether the person can answer a problem of the way keep: which system goes, what more is formatted, or that the old files stay. */
function answerable(p: PlanProblem): boolean {
  return p.field.startsWith('keep.') || KEEP_THE_FILES.test(p.text);
}

/** Whether ump asks which of several old systems is replaced. */
export function asksWhichSystem(problems: readonly PlanProblem[]): boolean {
  return problems.some((p) => p.field === 'keep.root');
}

/** Why a server's data cannot be kept at all, in ump's words; "" when it can, or when the person can answer what is in the way. */
export function keepImpossible(plan: Pick<DiskPlan, 'problems'>): string {
  return plan.problems.find((p) => !answerable(p))?.text ?? '';
}

/**
 * Whether keeping the data is what a person most likely wants: there is
 * something that looks like data, or that nobody can tell, it can be kept,
 * and nothing is left to answer.
 */
export function keepPreselected(survey: Pick<DiskSurvey, 'word'>, plan: Pick<DiskPlan, 'problems' | 'kept'>): boolean {
  return plan.problems.length === 0 && plan.kept > 0 && (survey.word === 'has-data' || survey.word === 'cannot-tell');
}

/**
 * The name of an item and what ump says of it, without the name twice: ump
 * begins its text with the name ("data/pg: xfs at …"), or has it in a
 * sentence ("Debian 13 on md1, 12 GB used"), and then name is "".
 */
export function itemWords(i: Pick<DiskItem, 'name' | 'text'>): { name: string; text: string } {
  if (i.name && i.text.startsWith(`${i.name}: `)) return { name: i.name, text: i.text.slice(i.name.length + 2) };
  if (!i.name || i.text.includes(i.name)) return { name: '', text: i.text };
  return { name: i.name, text: i.text };
}

/**
 * Whether what stays is worth a line: not the partitions that carry an
 * array or a volume group listed beside them, swap, empty things, and the
 * place of a boot loader without a file system.
 */
export function showsStaying(i: DiskItem): boolean {
  if (i.count > 0 || i.closed || i.mounts.length > 0) return true;
  if (i.role === 'boot') return i.holds !== '' && i.holds !== 'bytes';
  return !['carrier', 'swap', 'empty'].includes(i.role);
}

/** Where the new system has what stays, as far as ump's text does not say it: "was at /var, found at /var.old". */
export function mountedAt(i: Pick<DiskItem, 'mounts' | 'text'>): string[] {
  return i.mounts
    .filter((m) => m.was || !i.text.split(/[ ,;]+/).includes(m.at))
    .map((m) => (m.was ? `was at ${m.was}, found at ${m.at}` : m.needs === 'unlock' ? `at ${m.at} once somebody opens it` : `at ${m.at}`));
}

/** ump's warnings of a plan as footnotes: those of one item under a number, the others by themselves. */
export interface KeepNotes {
  /** The numbers at the items: gone first, then stays, by their place in the lists. */
  gone: number[][];
  stays: number[][];
  /** The text of each number; the first is 1. */
  notes: string[];
  /** What is about no item that is shown. */
  general: string[];
}

/** Said of a locked thing that no warning is about. */
const STAYS_LOCKED = 'It stays locked. The new system does not open it.';

/**
 * The footnotes of the two lists. Left out is what the lists say
 * themselves: the folders lost with the old root, and where a volume is
 * found that the new system cannot mount in its old place; and how much
 * room there is (room), which stands beside the choice it is about. A
 * decision that is saved has no warnings: its locked things are noted
 * from the lists.
 */
export function keepNotes(gone: readonly DiskItem[], stays: readonly DiskItem[], warnings: readonly SurveyNote[]): KeepNotes {
  const out: KeepNotes = { gone: [], stays: [], notes: [], general: [] };
  const used = new Set<SurveyNote>();
  const number = (text: string): number => {
    const at = out.notes.indexOf(text);
    return at >= 0 ? at + 1 : out.notes.push(text);
  };
  const said = (w: SurveyNote): boolean =>
    w.code === 'room' ||
    (w.code === 'lost' && gone.some((i) => i.key === w.key && i.folders.length > 0)) ||
    (w.code === 'moved' && stays.some((i) => i.key === w.key && i.mounts.some((m) => m.was !== '')));
  const of = (i: DiskItem): number[] => {
    const numbers: number[] = [];
    for (const w of i.key ? warnings.filter((w) => w.key === i.key) : []) {
      used.add(w);
      if (!said(w)) numbers.push(number(w.text));
    }
    return numbers;
  };
  out.gone = gone.map(of);
  out.stays = stays.map((i) => {
    const numbers = of(i);
    if (numbers.length === 0 && i.closed && i.mounts.length === 0) numbers.push(number(STAYS_LOCKED));
    return numbers;
  });
  out.general = warnings.filter((w) => !used.has(w) && !said(w)).map((w) => w.text);
  return out;
}

/** The key of the old root that a plan replaces; "" where it is not known. */
export function oldRoot(plan: Pick<DiskPlan, 'gone' | 'stays'> | null, keep: Pick<DiskWishKeep, 'root'>): string {
  return keep.root || ([...(plan?.gone ?? []), ...(plan?.stays ?? [])].find((i) => i.at === '/')?.key ?? '');
}

/** ump's word on the room that the new system needs beside the old one's files; "" without one. */
export function roomText(warnings: readonly SurveyNote[]): string {
  return warnings.find((w) => w.code === 'room')?.text ?? '';
}

/** How large a data folder on an old root is, by the look the plan was made from; -1 when that is not known. */
export function folderSize(survey: DiskSurvey | null, key: string, path: string): number {
  return survey?.things.find((t) => t.key === key)?.folders.find((f) => f.path === path)?.size ?? -1;
}

/** How many seconds before the look a thing was last written to; -1 when that is not known. */
export function writtenBeforeLook(survey: DiskSurvey | null, key: string): number {
  return survey?.things.find((t) => t.key === key)?.written ?? -1;
}
