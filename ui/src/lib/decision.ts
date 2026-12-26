// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What happens to a server's disks (docs/hosts.md, "What happens to a
// server's disks"): a person decides, from what the last look found; ump
// on the API's side makes the decision, words it and hashes it. These are
// the UI's words around it. Nothing here starts anything on a server.

import type { DecisionAllow, DiskDecision, DisksFree, DiskSurvey, DiskUse, DiskWish, DiskWishKeep, Host, SurveyDisk } from '../api/types';
import { formatDiskSize, plural } from './format';
import { holdDay, holderText } from './hold';
import { KEEP_ALL, keepWish } from './keep';

/** The answers to "What should happen to it?". */
export type Choice = 'keep' | 'disks' | 'erase' | 'leave';

/** What may be lost without a look, as the check before the first write takes it. */
export const BLIND_ALLOW: { allow: Exclude<DecisionAllow, 'listed'>; label: string }[] = [
  { allow: 'ifBlank', label: 'it is blank' },
  { allow: 'ifOldSystem', label: 'it is blank or has an old system and nothing else' },
  { allow: 'anything', label: 'whatever is on it. Everything is lost, and nobody will have seen it.' },
];

/** The wish of a decision without a look. */
export function blindWish(allow: Exclude<DecisionAllow, 'listed'>): DiskWish {
  return { way: 'erase', allow };
}

/** Frees the disks for everybody, wherever a decision is made. */
export const OTHERS_LABEL = 'Others may use this server without asking again';
export const OTHERS_LABEL_MANY = 'Others may use these servers without asking again';

/** Why somebody reads the choices and cannot make one (hosts.install). */
export const DECIDING_NEEDS = 'Deciding needs the right to install.';

/** The uses of a disk, as the choices name them. */
export const USE_LABEL: Record<DiskUse, string> = { system: 'New system', leave: 'Leave as it is', erase: 'Erase' };

/** Whether a disk takes no choice: a USB disk or one that cannot be written. It stays. */
export function fixedDisk(d: SurveyDisk): boolean {
  return d.kind === 'usb' || d.readOnly;
}

/** Whether a disk is a network volume of the provider, which stays unless somebody ticks it. */
export function providerVolume(d: SurveyDisk): boolean {
  return d.kind === 'volume' && !d.readOnly;
}

/**
 * The answer preselected for what a look found: erase everything for an
 * old system only, nothing where there is data or what nobody can tell,
 * and nothing for disks that look empty (there is nothing to decide).
 * Where there is data that can be kept, that goes before it
 * (keepPreselected).
 */
export function preselected(survey: DiskSurvey): Choice | null {
  return survey.word === 'old-system' ? 'erase' : null;
}

/** The uses preselected disk by disk: leave every disk with data, or what nobody can tell; no choice for the others. */
export function preselectedUses(survey: DiskSurvey): Record<string, DiskUse> {
  const out: Record<string, DiskUse> = {};
  for (const d of survey.disks) {
    if (fixedDisk(d) || d.word === 'has-data' || d.word === 'cannot-tell') out[d.key] = 'leave';
  }
  return out;
}

/** The wish of an answer, as POST …/disks/plan takes it; null where it is not one yet. */
export function wishOf(
  choice: Choice | null,
  survey: DiskSurvey | null,
  uses: Record<string, DiskUse>,
  volumes: string[],
  keep: DiskWishKeep = KEEP_ALL,
): DiskWish | null {
  if (!survey || choice === null || choice === 'leave') return null;
  if (choice === 'keep') return keepWish(keep);
  if (choice === 'erase') return { way: 'erase', allow: 'listed', volumes: [...volumes].sort() };
  const disks = survey.disks.map((d) => ({ key: d.key, use: fixedDisk(d) ? ('leave' as const) : uses[d.key] })).filter((d) => d.use !== undefined);
  return { way: 'disks', allow: 'listed', disks: disks as { key: string; use: DiskUse }[] };
}

/** The disks of the groups (volume groups, arrays, pools) that a disk is in, the disk itself left out. */
export function groupDisks(survey: DiskSurvey, key: string): string[] {
  const out = new Set<string>();
  for (const g of survey.groups) {
    if (g.disks.includes(key)) for (const k of g.disks) if (k !== key) out.add(k);
  }
  return [...out];
}

/** The disks that something of the survey lies on, through what it lies on. */
export function disksOfThing(survey: DiskSurvey, key: string): string[] {
  const disks = new Set(survey.disks.map((d) => d.key));
  const things = new Map(survey.things.map((t) => [t.key, t]));
  const out = new Set<string>();
  const walk = (k: string, depth: number) => {
    if (depth > 64) return;
    if (disks.has(k)) {
      out.add(k);
      return;
    }
    for (const on of things.get(k)?.on ?? []) walk(on, depth + 1);
  };
  walk(key, 0);
  return [...out];
}

/** ump's problem of a group split by the uses: one click gives the group's other disks the same use. */
export function isGroupProblem(text: string): boolean {
  return /: choose the same for (both|all of them)$/.test(text);
}

/** What changed, of a difference that a look found: its first sentence, "data/mail (40 GB) is new". */
export function whatChanged(difference: string): string {
  return (difference.split('. ')[0] ?? '').replace(/\.$/, '');
}

/**
 * Whether a decision no longer holds since an installation went through
 * with it, in the words of the condition DisksFree: it keeps the data and is
 * about the system that was replaced. Nothing changed that anybody has to
 * look for.
 */
export function isUsed(condition: Pick<DisksFree, 'reason' | 'message'> | null | undefined): boolean {
  return condition?.reason === 'Changed' && condition.message.includes(' was installed with this decision already');
}

/** What is said of such a decision. */
export const USED_DECISION = 'The server was installed with this decision already: it is about the system from before.';

/** A day and a time in UTC, as decisions are shown: "17 Dec 19:12". */
export function dayAndTime(at: string | null, now?: number): string {
  const day = holdDay(at, now);
  if (!day || !at) return day;
  return `${day} ${new Date(at).toISOString().slice(11, 16)}`;
}

const LONG_MONTHS = ['January', 'February', 'March', 'April', 'May', 'June', 'July', 'August', 'September', 'October', 'November', 'December'];

/** The day a decision runs out: "16 January", with the year when it is not the year of now. */
export function untilDay(expires: string | null, now: number = Date.now()): string {
  const d = new Date(expires ?? '');
  if (Number.isNaN(d.getTime())) return '';
  const day = `${d.getUTCDate()} ${LONG_MONTHS[d.getUTCMonth()] ?? ''}`;
  return d.getUTCFullYear() === new Date(now).getUTCFullYear() ? day : `${day} ${d.getUTCFullYear()}`;
}

/** What a decision does, in a few words: "erase everything", "disk by disk", "keep the data, replace the system", or what it takes without a look. */
export function decisionWay(d: Pick<DiskDecision, 'way' | 'allow'>): string {
  const blind = BLIND_ALLOW.find((b) => b.allow === d.allow);
  if (blind) return blind.allow === 'anything' ? 'without a look, whatever is on it may be lost' : `without a look, only if ${blind.label}`;
  if (d.way === 'keep') return 'keep the data, replace the system';
  return d.way === 'disks' ? 'disk by disk' : 'erase everything';
}

/** Whether a decision is that of the account's rule for new servers, as v1alpha1.DecidedByRule: nobody made it. */
export function decidedByRule(d: Pick<DiskDecision, 'source' | 'policy'>): boolean {
  return d.source === 'Policy' && d.policy === 'newServers';
}

/**
 * Whether a decision counts for no install on a server as it is: the rule's
 * holds for one only while the server waits in the rescue system, as
 * hostdisks.Elsewhere.
 */
export function ruleElsewhere(d: Pick<DiskDecision, 'source'>, { rescue }: Pick<Host, 'rescue'>): boolean {
  return d.source === 'Policy' && rescue?.state !== 'Ready' && rescue?.state !== 'NoAnswer';
}

/** A saved decision in a line: "Decided: erase everything. anna, 17 Dec 19:12. Until 16 January." */
export function decisionLine(d: DiskDecision, now?: number): string {
  if (decidedByRule(d)) return `Decided by the account's rule for new servers: ${decisionWay(d)}. ${dayAndTime(d.at, now)}.`;
  const who = [holderText(d.by), dayAndTime(d.at, now)].filter(Boolean).join(', ');
  const until = d.expires ? ` Until ${untilDay(d.expires, now)}.` : '';
  return `Decided: ${decisionWay(d)}. ${who}.${until}`;
}

/** What erasing everything loses, from the look: "All 3 disks. 7 things are lost, about 772 GB." */
export function eraseAllLine(survey: DiskSurvey): string {
  const disks = survey.disks.filter((d) => !fixedDisk(d) && !providerVolume(d));
  const lost = survey.things.filter((t) => ['system', 'boot', 'data', 'closed'].includes(t.role) && !t.on.some((k) => survey.disks.some((d) => d.key === k && (fixedDisk(d) || providerVolume(d)))));
  const used = lost.reduce((n, t) => n + Math.max(t.used, 0), 0);
  const all = disks.length === 1 ? 'The disk.' : `All ${disks.length} disks.`;
  if (lost.length === 0) return `${all} Nothing is lost.`;
  return `${all} ${plural(lost.length, 'thing')} ${lost.length === 1 ? 'is' : 'are'} lost${used > 0 ? `, about ${formatDiskSize(used)}` : ''}.`;
}
