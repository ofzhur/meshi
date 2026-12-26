// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The decision about a server's disks, as the mock API makes it: a small
// stand-in for ump's (pkg/disks) plan and decision, enough of it for the
// UI's tests: what goes and what stays by the uses of the disks, the
// problem of a group that is split, the warning about an old system that
// stays, the hash, and the host's summary and condition afterwards.

import type {
  DiskDecision,
  DiskItem,
  DiskPlan,
  DiskPlanRequest,
  DisksFree,
  DiskSurvey,
  DiskThing,
  DiskUse,
  HostDetail,
  HostDisks,
  PlanProblem,
  SurveyNote,
} from '../api/types';
import { disksOfThing, fixedDisk, providerVolume } from '../lib/decision';
import { formatDiskSize, plural } from '../lib/format';
import { hostTitle } from '../lib/host';
import { KEEP_ALL } from '../lib/keep';
import { looked } from './fixtures';
import { planKeep } from './mockKeep';
import { stillInRescue, waitsInRescue } from './mockRescue';

const DAY = 24 * 60 * 60 * 1000;

/** The roles of what a decision lists without losing anything of its own (hostdisks.LossOf). */
const NOT_LOST = ['carrier', 'swap', 'empty'];

/** Whether ump's decision lists a thing: partitions and whole disks unless swap or empty; anything else always. */
function listed(t: DiskThing): boolean {
  return t.kind === 'partition' || t.kind === 'whole-disk' ? t.role !== 'empty' && t.role !== 'swap' : true;
}

/** The things a system lies on, and its own: its root, boot and swap and what they lie on, as ump marks them. */
function systemThings(survey: DiskSurvey): Set<string> {
  const things = new Map(survey.things.map((t) => [t.key, t]));
  const out = new Set<string>();
  const down = (key: string) => {
    const t = things.get(key);
    if (!t || out.has(key)) return;
    out.add(key);
    t.on.forEach(down);
  };
  for (const t of survey.things) if (['system', 'boot', 'swap'].includes(t.role)) down(t.key);
  return out;
}

/** A hash of 64 hex digits of a text (FNV-1a, eight times with other seeds). */
export function mockHash(text: string): string {
  let out = '';
  for (let seed = 0; seed < 8; seed++) {
    let h = 0x811c9dc5 ^ seed;
    for (let i = 0; i < text.length; i++) {
      h ^= text.charCodeAt(i);
      h = Math.imul(h, 0x01000193) >>> 0;
    }
    out += h.toString(16).padStart(8, '0');
  }
  return out;
}

/**
 * A thing as a decision lists it, named and worded as ump does: a
 * partition or a disk with the disk it is on ("nvme0n1p3 on
 * S4GENA0M200001"), and a sentence for each ("Debian 12 on nvme0n1p3 on
 * S4GENA0M200001, 3.1 GB used"); system for a system's own things and
 * what they lie on.
 */
function item(survey: DiskSurvey, t: DiskThing, system: Set<string>): DiskItem {
  const disks = disksOfThing(survey, t.key);
  let name = (t.kind === 'partition' || t.kind === 'whole-disk') && t.label && t.role === 'data' ? `"${t.label}"` : t.name;
  const disk = disks.length === 1 ? survey.disks.find((d) => d.key === disks[0]) : undefined;
  if ((t.kind === 'partition' || t.kind === 'whole-disk') && disk?.id?.value) name += ` on ${disk.id.value.toUpperCase()}`;
  return {
    key: t.key,
    kind: t.kind,
    role: t.role,
    system: system.has(t.key),
    name,
    disks,
    at: '',
    mounts: [],
    canErase: false,
    text: itemText(survey, t, name),
    holds: t.holds,
    closed: t.role === 'closed',
    size: t.size,
    used: t.used,
    mounted: t.mounted,
    folders: t.role === 'system' ? t.folders.filter((f) => f.data).map((f) => f.path) : [],
    count: 0,
  };
}

/** What ump calls what carries others, by what it holds. */
const CARRIES: Record<string, string> = { LVM2_member: 'a part of a volume group', linux_raid_member: 'a part of an array', crypto_LUKS: 'an encrypted container' };

/** What ump says a thing is: its system, or its name and what it is. */
function itemText(survey: DiskSurvey, t: DiskThing, name: string): string {
  const used = t.used >= 0 ? `, ${formatDiskSize(t.used)} used` : ', used size not known';
  const at = t.at[0] ? ` at ${t.at[0]}` : '';
  const folders = t.folders.filter((f) => f.data).map((f) => f.path);
  if (t.role === 'system') {
    return `${survey.systems.find((y) => y.root === t.key)?.name ?? 'a system'} on ${name}${used}${folders.length > 0 ? `, with data in ${folders.join(', ')}` : ''}`;
  }
  if (t.role === 'boot') return `${name}: a boot partition${at}`;
  if (t.role === 'swap' || t.role === 'empty') return `${name}: ${t.role}`;
  if (t.role === 'closed') return `${name}: encrypted, locked: cannot tell what is in it`;
  const carries = CARRIES[t.holds];
  if (carries) return `${name}: ${carries}`;
  return `${name}: ${t.holds || 'nothing that is known'}${t.role === 'data' ? `${at}${used}` : ''}`;
}

const BLIND = ['ifBlank', 'ifOldSystem', 'anything'];

/** What a wish does to the disks of a look (null: nobody looked), as POST …/disks/plan answers it. */
export function mockPlan(host: HostDetail, kept: HostDisks | undefined, wish: DiskPlanRequest, now: number = Date.now()): DiskPlan {
  const plan = planOf(host, kept, wish, now);
  if (!plan.hash) return plan;
  const decision = mockDecision(plan, wish, '', false, '', 'Person', now);
  return { ...plan, nothingToLose: mockNothingToLose({ ...(kept ?? ({ survey: null, lastCheck: null } as HostDisks)), decision }, now, host) };
}

function planOf(host: HostDetail, kept: HostDisks | undefined, wish: DiskPlanRequest, now: number): DiskPlan {
  const survey = kept?.survey ?? null;
  const plan: DiskPlan = {
    resourceVersion: kept?.resourceVersion ?? '',
    disks: [],
    gone: [],
    stays: [],
    problems: [],
    warnings: [],
    hash: '',
    loses: false,
    lost: { count: 0, used: 0 },
    kept: 0,
    expires: null,
    needsName: false,
    nothingToLose: false,
  };
  const problem = (field: string, key: string, text: string) => plan.problems.push({ field, key, text } satisfies PlanProblem);
  const blind = BLIND.includes(wish.allow ?? '');
  if (wish.way !== 'erase' && wish.way !== 'disks' && wish.way !== 'keep') problem('way', '', `"${String(wish.way)}" is no way: erase, disks or keep`);
  if (blind) {
    if (plan.problems.length) return plan;
    if (survey) {
      problem('allow', '', 'the server was looked at: what may be lost is what that look lists');
      return plan;
    }
    plan.loses = wish.allow === 'anything';
    plan.hash = mockHash(JSON.stringify(['blind', wish.way, wish.allow, host.name]));
    plan.expires = plan.loses ? new Date(now + 30 * DAY).toISOString() : null;
    plan.needsName = (!!wish.free && true) || wish.allow === 'anything';
    return plan;
  }
  if (!survey) {
    problem('allow', '', `nobody has looked at the disks of ${hostTitle(host)}: look at it first, or decide without looking`);
    return plan;
  }
  if (plan.problems.length) return plan;
  if (wish.way === 'keep') {
    const system = systemThings(survey);
    const keep = wish.keep ?? KEEP_ALL;
    planKeep(survey, keep, plan, (t) => item(survey, t, system), listed);
    if (plan.problems.length) return plan;
    return finish(plan, [survey.hash, 'keep', plan.gone.concat(plan.stays).find((i) => i.at === '/')?.key, keep.keepRoot, keep.format], wish, now);
  }
  const uses: Record<string, DiskUse> = {};
  if (wish.way === 'erase') {
    for (const d of survey.disks) uses[d.key] = fixedDisk(d) || providerVolume(d) ? 'leave' : 'system';
    for (const k of wish.volumes ?? []) {
      const d = survey.disks.find((x) => x.key === k);
      if (!d || !providerVolume(d)) problem('volumes', k, `${k} is no volume of the provider that can be erased`);
      else uses[k] = 'system';
    }
  } else {
    for (const w of wish.disks ?? []) uses[w.key] = w.use;
    for (const d of survey.disks) {
      if (!uses[d.key]) problem('disks', d.key, `say what happens to ${d.id?.value || d.name}: system, erase or leave`);
    }
    if (plan.problems.length) return plan;
    if (!Object.values(uses).includes('system')) problem('disks', '', 'choose at least one disk for the new system');
  }
  const goes = (k: string) => uses[k] === 'system' || uses[k] === 'erase';
  plan.disks = survey.disks.map((d) => ({
    key: d.key,
    use: uses[d.key] ?? '',
    text: uses[d.key] === 'system' ? 'erased for the new system' : uses[d.key] === 'erase' ? 'erased, not used' : 'stays as it is',
  }));
  for (const g of survey.groups) {
    const gone = g.disks.filter(goes);
    const stays = g.disks.filter((k) => !goes(k));
    if (gone.length && stays.length) {
      const names = g.disks.map((k) => survey.disks.find((d) => d.key === k)?.name ?? k).join(' and ');
      problem('disks', stays[0] ?? '', `"${g.name}" lies on ${names}: choose the same for ${g.disks.length > 2 ? 'all of them' : 'both'}`);
    }
  }
  const system = systemThings(survey);
  for (const t of survey.things) {
    if (!listed(t)) continue;
    const on = disksOfThing(survey, t.key);
    if (on.some(goes)) plan.gone.push(item(survey, t, system));
    else {
      plan.stays.push(item(survey, t, system));
      if (t.role === 'system') {
        const where = on.map((k) => survey.disks.find((d) => d.key === k)?.name ?? k).join(' and ');
        plan.warnings.push({ code: 'old-system', key: t.key, text: `An old system stays on ${where} (${t.name}). The server may start that one` } satisfies SurveyNote);
      }
    }
  }
  if (plan.problems.length) return plan;
  return finish(plan, [survey.hash, wish.way, survey.disks.map((d) => uses[d.key])], wish, now);
}

/** What a plan without problems says of its lists, with the hash of what makes it another decision. */
function finish(plan: DiskPlan, made: unknown[], wish: DiskPlanRequest, now: number): DiskPlan {
  plan.loses = plan.gone.some((i) => i.role === 'data' || i.role === 'closed' || (wish.way === 'keep' && i.folders.length > 0));
  const lost = plan.gone.filter((i) => !NOT_LOST.includes(i.role));
  plan.lost = { count: lost.length, used: lost.reduce((n, i) => n + Math.max(i.used, 0), 0) };
  plan.kept = plan.stays.filter((i) => !NOT_LOST.includes(i.role) && i.role !== 'boot' && i.at !== '/').length;
  plan.hash = mockHash(JSON.stringify(made));
  plan.expires = plan.loses ? new Date(now + 30 * DAY).toISOString() : null;
  plan.needsName = !!wish.free && plan.loses;
  return plan;
}

/** What a decision does, as the API words it (hostdisks.Describe). */
export function mockWords(d: Pick<DiskDecision, 'way' | 'allow' | 'loses' | 'lost'>): string {
  switch (d.allow) {
    case 'ifBlank':
      return 'without a look: only if it is blank';
    case 'ifOldSystem':
      return 'without a look: only if it is blank or has an old system and nothing else';
    case 'anything':
      return 'without a look: whatever is on it may be lost';
  }
  const way = d.way === 'erase' ? 'erase everything' : d.way === 'keep' ? 'keep the data, replace the system' : 'disk by disk';
  if (d.lost.count === 0) return `${way}: nothing is lost`;
  if (!d.loses) return `${way}: an old system is lost, ${formatDiskSize(d.lost.used)} used`;
  return `${way}: ${plural(d.lost.count, 'thing')} are lost, about ${formatDiskSize(d.lost.used)} used`;
}

/** A decision as the API keeps it, from the plan it was made of. */
export function mockDecision(plan: DiskPlan, wish: DiskPlanRequest, by: string, free: boolean, note: string, source = 'Person', now: number = Date.now()): DiskDecision {
  const at = new Date(Math.floor(now / 1000) * 1000).toISOString().replace('.000Z', 'Z');
  // the look may be another one later: a decision names no keys of its things
  const kept = (i: DiskItem): DiskItem => ({ ...i, key: '', canErase: false });
  const d: DiskDecision = {
    way: wish.way,
    allow: wish.allow || 'listed',
    free,
    source,
    like: '',
    policy: '',
    by,
    at,
    expires: plan.loses ? new Date(Date.parse(at) + 30 * DAY).toISOString().replace('.000Z', 'Z') : null,
    note,
    disks: plan.disks.filter((d) => d.use === 'system' || d.use === 'erase'),
    gone: plan.gone.map(kept),
    stays: plan.stays.map(kept),
    usedBy: '',
    hash: plan.hash,
    survey: '',
    words: '',
    loses: plan.loses,
    lost: plan.lost,
    kept: plan.kept,
    keepRoot: wish.keep?.keepRoot ?? false,
    problem: '',
  };
  d.words = mockWords(d);
  return d;
}

const THEN_INSTALL =
  "start it from its disks, and install once its system runs: the install shuts it down cleanly itself. Where the account's key does not get in there, have it wait in the rescue system again first, without a reset";

/** Why an install that keeps the data cannot start on a server in the rescue system, as v1alpha1.WaitingKeepWhy; '' where it can, and for one that is not there. */
export function mockKeepWhy(h: HostDetail): string {
  if (!stillInRescue(h) || (waitsInRescue(h) && h.rescue?.clean)) return '';
  switch (h.rescue?.clean) {
    case true:
      return `the rescue system that it is in is not ready for an install: have it wait there again, then install; or ${THEN_INSTALL}`;
    case false:
      return `its old system was not shut down cleanly, as it was reset, or its power cut, while it ran: ${THEN_INSTALL}`;
  }
  return `nobody knows whether its old system was shut down cleanly: ${THEN_INSTALL}`;
}

/** The condition DisksFree of a host, as the host controller judges it (hostdisks.Free); h tells what was installed there, and where it is. */
export function mockFree(kept: HostDisks | undefined, now: number = Date.now(), h?: HostDetail): DisksFree {
  const d = kept?.decision ?? null;
  const survey = kept?.survey ?? null;
  const who = (d?.by ?? '').replace(/^user:/, '') || 'someone';
  if (!d) {
    if (!survey) return { status: 'Unknown', reason: 'NotLooked', message: 'meshi has not read its disks' };
    if (survey.word === 'blank') return { status: 'True', reason: 'Blank', message: 'its disks look empty' };
    return { status: 'False', reason: 'Undecided', message: 'there is something on its disks: decide what happens to it' };
  }
  if (d.allow === 'listed' && !survey) return { status: 'Unknown', reason: 'NotLooked', message: 'meshi has not read its disks' };
  if (d.way === 'keep' && d.usedBy && h?.installs.some((i) => i.operationID === d.usedBy && i.state === 'Succeeded')) {
    return { status: 'False', reason: 'Changed', message: `${h.serverName || h.name} was installed with this decision already: look at it and decide again` };
  }
  const check = kept?.lastCheck;
  // (as hostdisks.Void: the account's rule decides about a new server alone)
  if (d.source === 'Policy' && h?.acquisition.arrival !== 'New') return mockFree({ ...kept!, decision: null }, now, h);
  if (check && check.result !== 'Same' && check.decision === d.hash) {
    const what = (check.differences[0] ?? 'a look found what the decision does not cover').split('. ')[0];
    return { status: 'False', reason: 'Changed', message: `the disks changed since ${who} decided: ${what}` };
  }
  if (d.expires && Date.parse(d.expires) <= now) return { status: 'False', reason: 'RunOut', message: 'the decision is older than 30 days' };
  if (d.way === 'keep') {
    const why = h ? mockKeepWhy(h) : '';
    const message = why
      ? `its data is to be kept, and an install cannot start in the rescue system: ${why}`
      : `its data is to be kept: it can be installed${h && stillInRescue(h) ? ' from the rescue system that it waits in' : ''}, not claimed`;
    return { status: 'False', reason: 'KeepsData', message };
  }
  if (d.free && d.source === 'Policy') return { status: 'True', reason: 'Policy', message: "free by the account's rule for new servers: what the last look found may be erased" };
  if (d.free) return { status: 'True', reason: 'Freed', message: `${who} said on ${new Date(d.at ?? '').toUTCString().slice(5, 11)} that its disks may be erased` };
  return { status: 'False', reason: 'Decided', message: `decided by ${who}: ready to install` };
}

/** Whether a decision lets everything on the disks go (hostdisks.NothingToLose): what the last look found, or whatever is on them. */
export function mockNothingToLose(kept: HostDisks | undefined, now: number = Date.now(), h?: HostDetail): boolean {
  const d = kept?.decision;
  if (!d || d.way !== 'erase' || !['Decided', 'Freed'].includes(mockFree(kept, now, h).reason)) return false;
  return d.allow === 'anything' || (d.allow === 'listed' && d.gone.length > 0 && !d.stays.some((i) => !['carrier', 'swap', 'empty', 'boot'].includes(i.role)));
}

const STATE_OF: Record<string, 'None' | 'Decided' | 'Free' | 'Changed' | 'RunOut'> = {
  Changed: 'Changed',
  RunOut: 'RunOut',
  Freed: 'Free',
  Policy: 'Free',
  Decided: 'Decided',
  KeepsData: 'Decided',
};

/** Writes what the decision says to the host's summary, as the host controller does (noteDisks). */
export function noteDisks(h: HostDetail, kept: HostDisks | undefined, now: number = Date.now()) {
  const free = mockFree(kept, now, h);
  const d = kept?.decision ?? null;
  h.conditions = [
    ...h.conditions.filter((c) => c.type !== 'DisksFree'),
    { type: 'DisksFree', status: free.status, reason: free.reason, message: free.message, lastTransitionTime: new Date(now).toISOString() },
  ];
  if (!h.disks) {
    if (!d) return;
    h.disks = { word: 'not-looked', sentence: '', count: 0, size: 0, at: null, from: '', shape: '', reason: '', decision: 'None', way: '', by: '', decidedAt: null, gate: false, free: null, waits: false };
  }
  const waits = ['Undecided', 'Changed', 'RunOut'].includes(free.reason) && !h.consumer && !(h.hold && h.hold.reason !== 'Install') && !h.archive;
  h.disks = {
    ...h.disks,
    decision: d ? (STATE_OF[free.reason] ?? (d.free ? 'Free' : 'Decided')) : 'None',
    way: d?.way ?? '',
    by: d?.by ?? '',
    decidedAt: d?.at ?? null,
    free,
    waits,
  };
}

/** anna decided about a server with an old system: its data stays, and the system alone is replaced. */
export function decideToKeep(state: { disks: Record<string, HostDisks | undefined> }, h: HostDetail) {
  const { summary, answer } = looked('keep');
  h.disks = summary;
  const kept: HostDisks = { ...answer, host: h.name, resourceVersion: '1' };
  const wish: DiskPlanRequest = { way: 'keep', keep: { root: '', keepRoot: false, format: [] } };
  kept.decision = { ...mockDecision(mockPlan(h, kept, wish), wish, 'user:anna', false, ''), survey: kept.survey?.hash ?? '' };
  state.disks[`${h.namespace}/${h.name}`] = kept;
  noteDisks(h, kept);
}
