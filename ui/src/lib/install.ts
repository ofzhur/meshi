// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Installing an operating system on a server (docs/hosts.md, "Installing
// an operating system"): what keeps a host from it, the steps as people
// follow them, the words of the button, and how an installation ended.
// The host controller runs it, and the API refuses what these sentences
// say first: they are what the UI can see before it asks.

import type { ApiError } from '../api/client';
import type { Account, DiskDecision, DiskItem, DisksAfterwards, DiskSurvey, DisksWritten, HostDetail, HostDisks, HostInstall, Operation } from '../api/types';
import { ACQUISITION_LABEL, byteLength, isNotAcquired } from './acquisition';
import { fixedDisk, isUsed, providerVolume, USED_DECISION } from './decision';
import { formatDiskSize, plural } from './format';
import { heldRefusal, holderText } from './hold';
import { PROJECT_URL } from './project';
import { newHostKeyProblem } from './rescue';
import { busyProblem, isClaimed } from './power';
import { isOperationActive } from './status';
import { mayBeInRescue, stillInRescue } from './waiting';

/** The steps of install, as the host controller names them. */
export const INSTALL_STEPS = [
  'hold',
  'check',
  'look',
  'enter-provider-rescue',
  'load-image',
  'wait-image',
  'check-disks',
  'take-decision',
  'run-installer',
  'boot-from-disks',
  'reboot',
  'verify',
  'look-after',
] as const;

/**
 * The steps grouped as people follow them. The line stands before the
 * fourth group: from the installer on, the disks are written.
 */
export const INSTALL_GROUPS: readonly { label: string; steps: readonly string[] }[] = [
  { label: 'looked again', steps: ['hold', 'check', 'look'] },
  { label: 'rescue system', steps: ['enter-provider-rescue', 'load-image', 'wait-image'] },
  { label: 'checking the disks', steps: ['check-disks', 'take-decision'] },
  { label: 'installing', steps: ['run-installer'] },
  { label: 'starting', steps: ['boot-from-disks', 'reboot', 'verify'] },
  { label: 'looking after', steps: ['look-after'] },
];

/** The first group past the line. */
export const WRITTEN_GROUP = 3;

/** The group of a step of install; -1 for one that is none of them (a cleanup step, or none). */
export function installGroup(step: string): number {
  return INSTALL_GROUPS.findIndex((g) => g.steps.includes(step));
}

/** An operation's entry in the host's installs; undefined without one. */
export function installOf(host: Pick<HostDetail, 'installs'>, operationID: string): HostInstall | undefined {
  return host.installs.find((i) => i.operationID === operationID);
}

/** The latest install of a host; undefined without one. */
export function latestInstall(host: Pick<HostDetail, 'installs'>): HostInstall | undefined {
  return host.installs.at(-1);
}

/**
 * Whether an install may have written to the disks, as ump's checkpoint
 * says it: from the installer on, forward. The host's entry of the
 * install says nothing of it: it comes before the installer starts, and
 * an installer that stops before it writes leaves it. A cleanup leaves
 * the server in the rescue system, and does nothing else, where the disks
 * may have been written: one of leave-rescue alone says so; a cleanup
 * that goes on to start the old system or to put the hold back runs only
 * where nothing was written.
 */
export function mayHaveWritten(op: Operation): boolean {
  if (op.action !== 'install') return false;
  if (op.cleanup) return op.step === 'leave-rescue' && op.stepCount === 1;
  return installGroup(op.step) >= WRITTEN_GROUP;
}

/**
 * The words the host controller adds to the message of a failed install
 * that may have written; of one that keeps the data only the new system
 * can be half-written.
 */
const HALF_WRITTEN = /the (?:disks|new system) may be half-written/;

/** The note that carries HALF_WRITTEN, as the host controller appends it to an operation's message. */
const HALF_WRITTEN_NOTE = '; the disks may be half-written: install again, or release';

/** What it adds where the installer no longer knows the old system it was to replace: no install with the decision gets further. */
const DECIDE_AGAIN = 'the new system may be half-written: decide about its disks again, disk by disk, or release';

/**
 * What it adds to an install that ended between its installer and the new
 * system's first answer: one that keeps the data, and one of Talos. What to
 * do follows, and is not the same for both.
 */
const NOT_SEEN = 'the new system is written completely, but meshi did not see it run';

/** The whole note of an install that keeps the data. */
const NOT_SEEN_KEPT = `${NOT_SEEN}: look at the server; to install again, decide about its disks again; or release`;

/**
 * The host controller cuts a host's entry of an install to this many
 * characters: an entry this long may have lost HALF_WRITTEN.
 */
const ENTRY_CUT = 1024;

/**
 * The host controller cuts an operation's message to 4096 bytes after it
 * appended the note: a message longer than this may have lost it, and a
 * shorter one without it had none. The longest note of an install that
 * keeps the data is NOT_SEEN_KEPT.
 */
function operationCut(keeps: boolean): number {
  return 4096 - (keeps ? `; ${NOT_SEEN_KEPT}`.length : HALF_WRITTEN_NOTE.length);
}

/**
 * Whether the message of a host's entry of a failed install says that it
 * may have written; also an entry so long that it may have been cut
 * before those words, for it then cannot tell that nothing was.
 */
function entrySaysWritten(message: string): boolean {
  return HALF_WRITTEN.test(message) || message.includes(NOT_SEEN) || [...message].length >= ENTRY_CUT;
}

/** The same for the message of the operation, which is cut later and by bytes. */
function operationSaysWritten(message: string, keeps = false): boolean {
  return HALF_WRITTEN.test(message) || byteLength(message) > operationCut(keeps);
}

/**
 * Whether an install failed in a way that no other one with the same
 * decision gets past: what the installer saved of the old system went with
 * the rescue system it was in, and somebody has to decide again, disk by
 * disk; or the new system stands in the old one's place already.
 */
export function mustDecideAgain(op: Operation): boolean {
  return op.action === 'install' && (op.message.includes(DECIDE_AGAIN) || op.message.includes(NOT_SEEN_KEPT));
}

/**
 * Whether an install keeps the data and replaces the system alone: its
 * entry says so once the installer started, and before that the decision
 * that it takes.
 */
export function installKeeps(host: Pick<HostDetail, 'installs'>, op: Operation, decision: Pick<DiskDecision, 'way'> | null | undefined): boolean {
  return (installOf(host, op.id)?.way ?? decision?.way) === 'keep';
}

/**
 * Whether an install before the operation opID ("" for none yet) left
 * the disks written: what an install writes to (written) names it while
 * nobody installed again, and the host's installs say it of the latest
 * that wrote, until one ends well. Cancelling the next install then
 * brings no old system back, also before its own line. What an install
 * that went through wrote is its new system, as the host controller
 * counts it, also where written still names it (it ended while it
 * looked afterwards).
 */
export function writtenBefore(host: Pick<HostDetail, 'installs'>, opID: string, written: DisksWritten | null | undefined): boolean {
  const went = (id: string) => host.installs.some((i) => i.operationID === id && i.state === 'Succeeded');
  if (written && written.operationID !== opID && !went(written.operationID)) return true;
  for (const i of [...host.installs].reverse()) {
    if (i.operationID === opID) continue;
    if (i.state === 'Succeeded') return false;
    // one whose end was not recorded may have written
    if (i.state === 'Running' || entrySaysWritten(i.message)) return true;
  }
  return false;
}

/**
 * What Cancel… says of an install: before the line the old system starts
 * again; after it, where an earlier install wrote (before), or where the
 * server was in the rescue system before, or may have been (waited), it does
 * not.
 */
export function installCancelLabel(op: Operation, before: boolean, waited = false): string {
  return mayHaveWritten(op) || before || waited ? 'Cancel…' : 'Cancel: the old system starts again…';
}

/**
 * Whether an install leaves its server in a rescue system where it ends or is
 * cancelled before it writes: the server was there before, or may have been. One
 * that keeps the data and does not know which system runs asks the server first: it
 * shuts down the system on the disks, and starts that again. After the look nobody
 * can know that only where the install went into ump's rescue system from there.
 */
export function installStaysThere(host: Pick<HostDetail, 'rescue'>, op: Operation, keeps: boolean): boolean {
  if (stillInRescue(host)) return true;
  return mayBeInRescue(host) && (!keeps || INSTALL_STEPS.findIndex((s) => s === op.step) > INSTALL_STEPS.indexOf('look'));
}

/**
 * Whether an install that keeps the data may still be before the reset
 * into the rescue system: it shuts the server down first, and one that is
 * cancelled there leaves it shut down where an earlier install half-wrote
 * its disks, for meshi starts nothing from them.
 */
function mayShutDown(op: Operation): boolean {
  return !op.cleanup && INSTALL_STEPS.findIndex((s) => s === op.step) <= INSTALL_STEPS.indexOf('enter-provider-rescue');
}

/**
 * The sentence the cancel dialog adds for an install; keeps for one that keeps
 * the data, waited for a server that was in the rescue system before, or may
 * have been, and ready for one that still waits there: the install did not take
 * it out yet.
 */
export function installCancelSentence(op: Operation, before: boolean, keeps = false, waited = false, ready = false): string {
  if (keeps && mayHaveWritten(op)) {
    return 'The new system may be half-written, and what was to stay is not touched: the server stays in the rescue system until you install again, decide about its disks again, or release it.';
  }
  if (mayHaveWritten(op)) return 'The disks are half-written: the server stays in the rescue system until you install again or release it.';
  if (keeps && before && mayShutDown(op)) {
    return 'An earlier install wrote to the disks. The server stays as it is, and may stay shut down where this install shut it down: the message says so then.';
  }
  if (before) return 'An earlier install wrote to the disks: the server stays in the rescue system until you install again or release it.';
  if (waited && ready) return 'Nothing has been written yet: the server stays in the rescue system. meshi does not start it from its disks.';
  if (waited) return 'Nothing has been written yet. The server was in the rescue system before, or may have been: meshi does not start it from its disks.';
  if (keeps) return 'Nothing has been written yet: the old system starts again. A server that hangs while it shuts down is not reset: the message says so then.';
  return 'Nothing has been written yet: the old system starts again.';
}

/** That sentence for a host that a cluster claimed: nobody else installs it again, nor releases it while the claim stands. */
export function clusterCancelSentence(sentence: string): string {
  return sentence.replace(/until you install again.*$/, 'until its cluster installs again, or someone releases it once the claim is gone.');
}

/** A time of day in UTC, as decisions are shown: "20:41". */
export function clockTime(at: string | null): string {
  const d = new Date(at ?? '');
  return Number.isNaN(d.getTime()) ? '' : d.toISOString().slice(11, 16);
}

/**
 * Why a host takes no install, as the API refuses it; null when nothing
 * the UI can see is in the way. A host with data that nobody decided
 * about is not refused here: the dialog asks. Without its account (not
 * read yet) only what the host says counts: the API has the last word.
 * canWriteAccount says whether the principal holds accounts.write in the
 * host's namespace.
 */
export function installProblem(host: HostDetail, account: Account | undefined, canWriteAccount: boolean): string | null {
  const caps = host.accountCapabilities;
  const busy = busyProblem(host, true);
  if (busy) return busy;
  if (isClaimed(host)) return 'Never on a claimed host, also not with force';
  if (host.phase === 'Missing') return 'The account does not list the server';
  // held after an install it can be installed again
  if (host.hold && host.hold.reason !== 'Install') return heldRefusal(host) ?? null;
  if (!host.detailsUpdated) return 'Its details are not read yet: refresh it first';
  if (isNotAcquired(host.acquisition.state)) return `Acquire it or accept it first: ${ACQUISITION_LABEL[host.acquisition.state]}`;
  if (caps.length > 0 && !(caps.includes('rescue') && caps.includes('power'))) {
    return "The account's provider has no rescue system meshi can start";
  }
  if (account?.paused) return 'The account is paused';
  if (account && !account.inspection?.sshKeySecret) {
    return "The account has no SSH key: meshi arms the rescue system with it, and the new system's administrator gets its public half";
  }
  const newHostKey = account && newHostKeyProblem(account, canWriteAccount);
  if (newHostKey) return newHostKey;
  if (!host.ipv4) return 'The server has no IPv4 address to reach its rescue system at';
  return null;
}

const LABEL = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;

/** The longest host name. */
export const MAX_HOSTNAME = 253;

/**
 * Checks the new system's host name as the API does: labels of a-z, 0-9
 * and "-", neither starting nor ending with "-", joined by dots, at most
 * 253 characters, no dot at the end. Null when it passes.
 */
export function checkHostname(name: string): string | null {
  if (!name) return 'is required';
  if (name.length > MAX_HOSTNAME) return `must be at most ${MAX_HOSTNAME} characters`;
  if (name.endsWith('.')) return 'must not end with a dot';
  for (const label of name.split('.')) {
    if (!label) return 'has an empty part between two dots';
    if (label.length > 63) return 'has a part longer than 63 characters';
    if (!LABEL.test(label)) return 'use a-z, 0-9 and "-" between the dots; no part starts or ends with "-"';
  }
  return null;
}

/** The host name the dialog starts from: the server's name where it passes the rule, else none. */
export function defaultHostname(host: Pick<HostDetail, 'serverName'>): string {
  return checkHostname(host.serverName) === null ? host.serverName : '';
}

const FAMILIES: Record<string, string> = {
  archlinux: 'Arch Linux',
  cachyos: 'CachyOS',
  debian: 'Debian',
  freebsd: 'FreeBSD',
  nixos: 'NixOS',
  talos: 'Talos',
  ubuntu: 'Ubuntu',
};

/** The system of a profile's os as people name it: debian-13 is Debian 13; one it does not know stays as it is. */
export function systemTitle(os: string): string {
  const m = /^([a-z]+)(?:-([0-9][0-9.]*))?$/.exec(os);
  if (!m?.[1]) return os;
  const family = FAMILIES[m[1]] ?? m[1].charAt(0).toUpperCase() + m[1].slice(1);
  return m[2] ? `${family} ${m[2]}` : family;
}

/**
 * What the install button says it does: the number of disks the decision
 * erases, or that it keeps the data; Install alone where nothing is
 * erased that anybody saw.
 */
export function installLabel(decision: Pick<DiskDecision, 'allow' | 'disks'> & Partial<Pick<DiskDecision, 'way'>> | null): string {
  if (!decision || decision.allow === 'ifBlank') return 'Install';
  if (decision.way === 'keep') return 'Replace the system, keep the data';
  if (decision.allow === 'ifOldSystem' || decision.allow === 'anything') return 'Erase the disks and install';
  const n = decision.disks.length;
  return n === 0 ? 'Install' : `Erase ${plural(n, 'disk')} and install`;
}

/**
 * The problems of a refused install by field (machineConfig, params.hostname, …);
 * {} for an answer that names none. The sentences about a machine configuration are
 * ump's, and may hold "; " and "word: " themselves: only a field of the request
 * begins a new problem.
 */
export function installProblems(err: ApiError): Record<string, string> {
  if (err.status !== 422) return {};
  const found = [...err.message.matchAll(/(?:^|; )(action|confirm|machineConfig|params\.[A-Za-z]+): /g)];
  const out: Record<string, string> = {};
  found.forEach((m, i) => (out[m[1] ?? ''] = err.message.slice(m.index + m[0].length, found[i + 1]?.index)));
  return out;
}

/** Whether a system that an installer named is Talos: "Talos (v1.15.0)". */
export function isTalos(system: string): boolean {
  return system.startsWith('Talos');
}

/**
 * Whether an install of Talos, which takes one disk, erases other disks of its
 * server too: with the way erase, and on a server whose disks look empty, unless
 * nothing but one disk is there to erase. USB disks, disks that cannot be written
 * and the provider's volumes stay with that way.
 */
export function erasesOthers(chosen: Pick<DiskDecision, 'way' | 'allow' | 'disks'> | null, survey: Pick<DiskSurvey, 'disks'> | null): boolean {
  if (chosen && chosen.way !== 'erase') return false;
  if (chosen?.allow === 'listed') return chosen.disks.length !== 1;
  return survey?.disks.filter((d) => !fixedDisk(d) && !providerVolume(d)).length !== 1;
}

const KINDS: Record<string, [string, string]> = {
  partition: ['partition', 'partitions'],
  array: ['array', 'arrays'],
  volume: ['volume', 'volumes'],
  container: ['encrypted container', 'encrypted containers'],
  snapshot: ['snapshot', 'snapshots'],
  'whole-disk': ['whole disk', 'whole disks'],
};

/**
 * The roles of what a decision lists without losing anything of its own,
 * as the API counts a loss (hostdisks.LossOf): partitions and disks that
 * carry an array or a volume group listed beside them, swap, and empty
 * things.
 */
const NOT_LOST = ['carrier', 'swap', 'empty'];

/**
 * The name of the system whose root a decision lists: the look's, by the
 * root's name, which ump gives a partition or a disk with its disk
 * ("nvme0n1p3 on S4GENA0M200001"); else the item's name.
 */
function systemName(i: DiskItem, survey: DiskSurvey | null | undefined): string {
  const names = new Map((survey?.things ?? []).map((t) => [t.key, t.name]));
  const found = survey?.systems.find((s) => {
    const root = names.get(s.root);
    return root !== undefined && (i.name === root || i.name.startsWith(`${root} on `));
  });
  return found?.name || i.name;
}

/**
 * What a decision loses, in a line: the data by kind and its size, and
 * the systems apart, for their names are the server's: "5 volumes, about
 * 740 GB" and ["Debian 12"]. The look (survey) names the systems; ump's
 * texts are sentences about each item.
 */
export function goneSummary(gone: readonly DiskItem[], survey: DiskSurvey | null | undefined): { data: string; systems: string[] } {
  const systems: string[] = [];
  const counts = new Map<string, number>();
  let used = 0;
  let own = 0;
  for (const i of gone) {
    if (i.count === 0 && NOT_LOST.includes(i.role)) continue;
    own++;
    if (i.role === 'system') {
      const name = systemName(i, survey);
      if (!systems.includes(name)) systems.push(name);
      continue;
    }
    // a system's boot partition goes with the system
    if (i.system) continue;
    const kind = KINDS[i.kind] ?? ['thing', 'things'];
    counts.set(kind.join('|'), (counts.get(kind.join('|')) ?? 0) + (i.count > 0 ? i.count : 1));
    used += Math.max(i.used, 0);
  }
  const parts = [...counts].map(([k, n]) => {
    const [one, many] = k.split('|') as [string, string];
    return plural(n, one, many);
  });
  if (parts.length > 0 && used > 0) parts.push(`about ${formatDiskSize(used)}`);
  // neither a system nor data (a boot partition alone, say): what is gone, counted
  if (parts.length === 0 && systems.length === 0 && gone.length > 0) parts.push(plural(own || gone.length, 'thing'));
  return { data: parts.join(', '), systems };
}

/**
 * What a decision keeps, by name, without what only carries it, swap and
 * empty things: ["data/pg", "\"backup\" on V1G0CCCC"].
 */
export function staysNames(stays: readonly DiskItem[]): string[] {
  return stays.filter((i) => i.count > 0 || !NOT_LOST.includes(i.role)).map((i) => i.name || i.text);
}

/** What changed about the disks since the person chose; "" for nothing. */
export function changedMeanwhile(answer: HostDisks | null, chosen: DiskDecision | null): string {
  if (!answer) return '';
  const reason = answer.condition?.reason ?? '';
  if (chosen) {
    if (answer.decision?.hash !== chosen.hash) {
      return answer.decision ? `${holderText(answer.decision.by)} decided something else meanwhile.` : 'The decision was taken back meanwhile.';
    }
    if (isUsed(answer.condition)) return USED_DECISION;
    if (reason === 'Changed') return 'A new look found what the decision does not cover.';
    if (reason === 'RunOut') return 'The decision ran out meanwhile.';
    return '';
  }
  if (answer.decision) return `${holderText(answer.decision.by)} decided about its disks meanwhile.`;
  if (answer.survey && answer.survey.word !== 'blank') return 'A new look found something on its disks.';
  return '';
}

/** How an installation ended, by what the UI can see of it. */
export type InstallEndKind =
  /** Nothing was written: it stopped before the restart, or in the rescue system. */
  | 'not-installed'
  /** Writing had begun, and it failed: the server waits in the rescue system. Where the data was to be kept, only the new system is half-written. */
  | 'half-written'
  /** The new system is written completely, and nobody saw it run: the installation ended before. */
  | 'not-seen'
  /** The new system is installed, but the server started the old one. */
  | 'old-system'
  /** Installed, but something that was to stay is not there. */
  | 'missing'
  | 'installed';

/** The message of an installation whose server started its old system (ump's ErrOldSystem, as the host controller words it). */
const OLD_SYSTEM = /started the old one/;

/**
 * How an install operation ended; null while it runs, and for another
 * action. Without its entry in the host's installs the installer never
 * started; an entry that succeeded is a new system that answered, also
 * where the operation was cancelled, or ran out of time, while it looked
 * at the disks afterwards. Otherwise the host controller's message says
 * whether it may have written: an installer that refused, or could not
 * be fetched, wrote nothing, and its server starts the old system again.
 */
export function installEnd(op: Operation, host: Pick<HostDetail, 'installs'>, afterwards: DisksAfterwards | null | undefined): InstallEndKind | null {
  if (op.action !== 'install' || isOperationActive(op.state)) return null;
  const entry = installOf(host, op.id);
  if (op.state === 'Succeeded' || entry?.state === 'Succeeded') {
    return afterwards?.operationID === op.id && afterwards.result === 'Failed' ? 'missing' : 'installed';
  }
  if (!entry) return 'not-installed';
  if (OLD_SYSTEM.test(op.message)) return 'old-system';
  if (op.message.includes(NOT_SEEN)) return 'not-seen';
  return operationSaysWritten(op.message, entry.way === 'keep') ? 'half-written' : 'not-installed';
}

/**
 * The install whose profile and host name Install again… fills in: the
 * operation's own where it failed while writing, or later; for one that ended
 * before its installer, after an earlier install may have half-written
 * the disks (its message says so), the latest install, which is that
 * one. Undefined where the person starts afresh.
 */
export function installAgainFrom(op: Operation, host: Pick<HostDetail, 'installs'>, kind: InstallEndKind | null): HostInstall | undefined {
  const entry = installOf(host, op.id);
  if (kind === 'half-written' || kind === 'not-seen') return entry;
  if (kind === 'not-installed' && !entry && operationSaysWritten(op.message)) return latestInstall(host);
  return undefined;
}

/**
 * What the look at the new system found, in words, and what is not there:
 * ump's sentences, which name what the server has (each goes in a <bdi> of
 * its own); text "" where there is nothing to say. Why nobody could look
 * stands in the operation's message.
 */
export function afterwardsText(afterwards: DisksAfterwards | null | undefined, entry: HostInstall | undefined): { text: string; missing: string[] } {
  const none = { text: '', missing: [] };
  if (!afterwards || !entry || afterwards.operationID !== entry.operationID) return none;
  const kept = entry.way === 'disks' || entry.way === 'keep';
  switch (afterwards.result) {
    case 'Passed':
      return kept ? { text: 'Everything that was to stay is there.', missing: [] } : none;
    case 'Failed':
      return { text: 'Not mounted or not there:', missing: afterwards.missing };
    case 'NotLooked':
      if (!kept) return none;
      return {
        text: isTalos(entry.system)
          ? 'Talos has no SSH: nobody could look whether what was to stay is there.'
          : 'Nobody could look whether what was to stay is there; the message says why.',
        missing: [],
      };
  }
  return none;
}

/** Where troubleshooting.md says how to change a server's start order, and why meshi does not. */
export const START_ORDER_HELP = `${PROJECT_URL}/blob/main/docs/troubleshooting.md#the-old-system-started-again`;
