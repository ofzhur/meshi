// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Installing an operating system on a server (docs/hosts.md, "Installing
// an operating system"): what keeps a host from it, the steps as people
// follow them, the words of the button, and how an installation ended.
// The host controller runs it, and the API refuses what these sentences
// say first: they are what the UI can see before it asks.

import type { Account, DiskDecision, DiskItem, DisksAfterwards, DiskSurvey, DisksWritten, HostDetail, HostDisks, HostInstall, Operation } from '../api/types';
import { ACQUISITION_LABEL, byteLength, isNotAcquired } from './acquisition';
import { formatDiskSize, plural } from './format';
import { heldRefusal, holderText } from './hold';
import { PROJECT_URL } from './project';
import { rescueKeyUnreported } from './rescue';
import { isOperationActive } from './status';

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

/** The words the host controller adds to the message of a failed install that may have written. */
const HALF_WRITTEN = 'the disks may be half-written';

/** The note that carries HALF_WRITTEN, as the host controller appends it to an operation's message. */
const HALF_WRITTEN_NOTE = '; the disks may be half-written: install again, or release';

/**
 * The host controller cuts a host's entry of an install to this many
 * characters: an entry this long may have lost HALF_WRITTEN.
 */
const ENTRY_CUT = 1024;

/**
 * The host controller cuts an operation's message to 4096 bytes after it
 * appended HALF_WRITTEN_NOTE: a message longer than this may have lost
 * the note, and a shorter one without it had none.
 */
const OPERATION_CUT = 4096 - HALF_WRITTEN_NOTE.length;

/**
 * Whether the message of a host's entry of a failed install says that it
 * may have written; also an entry so long that it may have been cut
 * before those words, for it then cannot tell that nothing was.
 */
function entrySaysWritten(message: string): boolean {
  return message.includes(HALF_WRITTEN) || [...message].length >= ENTRY_CUT;
}

/** The same for the message of the operation, which is cut later and by bytes. */
function operationSaysWritten(message: string): boolean {
  return message.includes(HALF_WRITTEN) || byteLength(message) > OPERATION_CUT;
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
 * again; after it, or where an earlier install wrote (before), the server
 * stays in the rescue system.
 */
export function installCancelLabel(op: Operation, before: boolean): string {
  return mayHaveWritten(op) || before ? 'Cancel…' : 'Cancel: the old system starts again…';
}

/** The sentence the cancel dialog adds for an install. */
export function installCancelSentence(op: Operation, before: boolean): string {
  if (mayHaveWritten(op)) return 'The disks are half-written: the server stays in the rescue system until you install again or release it.';
  if (before) return 'An earlier install wrote to the disks: the server stays in the rescue system until you install again or release it.';
  return 'Nothing has been written yet: the old system starts again.';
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
 */
export function installProblem(host: HostDetail, account: Account | undefined): string | null {
  const caps = host.accountCapabilities;
  if (isOperationActive(host.lastOperation?.state)) return 'An operation is running on this host';
  if (host.phase === 'Claimed') return 'Never on a claimed host, also not with force';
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
  if (account && rescueKeyUnreported(account.type) && !account.inspection?.passwordToNewHostKey) {
    return "Hetzner Cloud reports no host key for its rescue system: allow the first one in the account's SSH settings";
  }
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
 * erases; Install alone where nothing is erased that anybody saw.
 */
export function installLabel(decision: Pick<DiskDecision, 'allow' | 'disks'> | null): string {
  if (!decision || decision.allow === 'ifBlank') return 'Install';
  if (decision.allow === 'ifOldSystem' || decision.allow === 'anything') return 'Erase the disks and install';
  const n = decision.disks.length;
  return n === 0 ? 'Install' : `Erase ${plural(n, 'disk')} and install`;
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
  /** Writing had begun, and it failed: the server waits in the rescue system. */
  | 'half-written'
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
  return operationSaysWritten(op.message) ? 'half-written' : 'not-installed';
}

/**
 * The install whose profile and host name Install again… fills in: the
 * operation's own where it failed while writing; for one that ended
 * before its installer, after an earlier install may have half-written
 * the disks (its message says so), the latest install, which is that
 * one. Undefined where the person starts afresh.
 */
export function installAgainFrom(op: Operation, host: Pick<HostDetail, 'installs'>, kind: InstallEndKind | null): HostInstall | undefined {
  const entry = installOf(host, op.id);
  if (kind === 'half-written') return entry;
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
  const kept = entry.way === 'disks';
  switch (afterwards.result) {
    case 'Passed':
      return kept ? { text: 'Everything that was to stay is there.', missing: [] } : none;
    case 'Failed':
      return { text: 'Not mounted or not there:', missing: afterwards.missing };
    case 'NotLooked':
      return kept ? { text: 'Nobody could look whether what was to stay is there; the message says why.', missing: [] } : none;
  }
  return none;
}

/** Where troubleshooting.md says how to change a server's start order, and why meshi does not. */
export const START_ORDER_HELP = `${PROJECT_URL}/blob/main/docs/troubleshooting.md#the-old-system-started-again`;
