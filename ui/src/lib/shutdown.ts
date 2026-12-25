// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// How a server's own system is shut down before the server starts into the
// rescue system (docs/hosts.md, "Acquiring through the rescue system"): when
// meshi may reset one that runs on, and how an operation ended for which one did
// not go off.

import type { Host, HostDetail, Operation } from '../api/types';
import { formatRelative, plural } from './format';
import { PROJECT_URL } from './project';
import { mayBeInRescue, rescueUnknown, stillInRescue } from './waiting';

/** What to do about such a server, in the documentation. */
export const SHUTDOWN_HELP = `${PROJECT_URL}/blob/main/docs/troubleshooting.md#a-server-that-does-not-shut-down`;

/**
 * What the dialog asks before a server that runs may be reset (the parameter
 * hard of acquire-rescue): none where nothing is lost by that, or nothing runs;
 * may where it is the person's choice; must where the ISP does not say whether
 * the server is on. Nobody can follow a shutdown then, and without the
 * permission the operation ends before it begins.
 */
export type ResetAsk = 'none' | 'may' | 'must';

/**
 * What to ask for this server. nothingToLose is GET …/disks' word that a
 * decision lets everything on the disks go. A server that waited in the rescue
 * system and does not answer there may run its own system by now, and so may one
 * of which nobody knows which system it runs.
 */
export function resetAsk(host: Pick<Host, 'power' | 'rescue'>, nothingToLose: boolean): ResetAsk {
  if (nothingToLose || host.power === 'off') return 'none';
  if (stillInRescue(host) && host.rescue?.state !== 'NoAnswer') return 'none';
  return host.power === 'unknown' ? 'must' : 'may';
}

/** The words of the box for each: what it allows. */
export const RESET_LABEL: Record<Exclude<ResetAsk, 'none'>, string> = {
  may: 'Reset it if it does not shut down within 5 minutes. What it has not written yet is lost.',
  must: 'Reset it without a shutdown. What it has not written yet is lost.',
};

/** What holds without the box, or why it has to be ticked. */
export const RESET_HELP: Record<Exclude<ResetAsk, 'none'>, string> = {
  may: 'Without this, a server that is still on after 15 minutes runs on, and the operation fails.',
  must: 'The ISP does not say whether this server is on, so meshi cannot see whether it shuts down, and does not begin without this. Refresh asks the ISP again.',
};

/** The same box for a selection: the servers that it is about, of which a dialog names those with must. */
export function resetForMany(ask: Exclude<ResetAsk, 'none'>, n: number, names = ''): { label: string; help: string } {
  if (ask === 'may') {
    return {
      label: `Reset ${n === 1 ? 'the one that' : `those of ${n} that`} ${n === 1 ? 'does' : 'do'} not shut down within 5 minutes. What ${n === 1 ? 'it has' : 'they have'} not written yet is lost.`,
      help: RESET_HELP.may,
    };
  }
  return {
    label: `Reset ${plural(n, 'server')} without a shutdown. What ${n === 1 ? 'it has' : 'they have'} not written yet is lost.`,
    help: `The ISP does not say whether ${names} ${n === 1 ? 'is' : 'are'} on, so meshi cannot see whether ${n === 1 ? 'it shuts' : 'they shut'} down. Without this, ${n === 1 ? 'it stays as it is, and is' : 'they stay as they are, and are'} not counted.`,
  };
}

/**
 * How one server of a selection comes to its restart, in a few words: what of it
 * is cut off, if anything is. allowed says that the box for it is ticked.
 */
export function restartWords(host: Pick<Host, 'power' | 'rescue' | 'disks'>, nothingToLose: boolean, allowed: boolean): string {
  if (host.power === 'off') return 'it is off: nothing to shut down';
  const ask = resetAsk(host, nothingToLose);
  if (ask === 'none' && !nothingToLose) return 'it runs a rescue system: it is reset into a fresh one';
  if (host.power === 'unknown') return 'it is reset without a shutdown';
  if (nothingToLose || allowed) return 'it is reset if it does not shut down within 5 minutes';
  return host.disks?.word === 'blank' ? 'it is shut down, or reset at once if it answers nothing' : 'it is shut down, and runs on if it does not go off';
}

/**
 * Whether the disks were empty at the last look, and nothing was installed since
 * (emptyDisks in internal/controller/shutdown.go): an installer that started after
 * the look may have written a system, however its operation ended.
 */
function emptyDisks({ disks, installs }: Pick<HostDetail, 'disks' | 'installs'>): boolean {
  if (disks?.word !== 'blank') return false;
  const looked = Date.parse(disks.at ?? '');
  return !installs.some((i) => i.startedAt !== null && !(Date.parse(i.startedAt) < looked));
}

/** What meshi does with the server until it runs the rescue system, in the dialog; one item of the list each. */
export function shutdownSteps(host: Pick<HostDetail, 'power' | 'rescue' | 'disks' | 'installs'>, nothingToLose: boolean, back: boolean): string[] {
  const then = back ? 'resets it back to its disks' : 'leaves it there';
  if (host.power === 'off') {
    return [
      `The server is off, so there is nothing to shut down. meshi starts it in the rescue system, and ${back ? 'switches it off again at the end' : 'leaves it there'}.`,
      'If somebody has switched it on meanwhile, meshi asks its system to shut down first.',
    ];
  }
  const silent = host.rescue?.state === 'NoAnswer';
  if (stillInRescue(host) && !silent) {
    return [`The server runs a rescue system, so there is nothing to shut down. meshi resets it into a fresh one, and ${then}.`];
  }
  const unknown = rescueUnknown(host);
  const rescue = silent || unknown ? 'a fresh rescue system' : 'the rescue system';
  const which = unknown
    ? ['Nobody knows which system runs there: it may be the rescue system, or its own. meshi takes it for its own, which may have something to lose.']
    : [];
  if (host.power === 'unknown') {
    return [
      ...which,
      `Whatever runs on the server stops. meshi resets it into ${rescue} without a shutdown, and ${then}.`,
      ...(nothingToLose ? ['The ISP does not say whether this server is on. meshi may reset it, as everything on its disks may be erased.'] : []),
    ];
  }
  return [
    ...which,
    `Whatever runs on the server stops. meshi asks its system to shut down, and waits until the ISP says that the server is off. Then it starts it in ${rescue}, and ${then}.`,
    // somebody may have installed a system by hand since
    ...(emptyDisks(host)
      ? [`Its disks looked empty at the last look (${formatRelative(host.disks?.at ?? null)}). If nothing answers there now, meshi resets it at once, without a shutdown.`]
      : []),
    ...(nothingToLose ? ['If it does not shut down within 5 minutes, meshi resets it, as everything on its disks may be erased.'] : []),
  ];
}

/**
 * How an acquisition through the rescue system ended for a server that did not
 * go off in time: it runs on; it went off later, and meshi started its own
 * system, which answers (again) or does not yet (quiet); it is off; nobody knows
 * whether it is (unsure); or it was not asked to, as the ISP does not say
 * whether it is on (refused).
 */
export type ShutdownEnd = 'runs' | 'again' | 'quiet' | 'off' | 'unsure' | 'refused';

/**
 * What the host controller says at the end of the cleanup of such a server
 * (leftText in internal/controller/rescue_own.go and waitedNote in stay.go); null
 * where the panel "Rescue system" says what holds. After any other word, as of a
 * cleanup that did not finish, the server may be off.
 */
const LEFT: [string, ShutdownEnd | null][] = [
  ['the server went off, and its own system runs again', 'again'],
  ['the server was started from its disks, and does not answer yet', 'quiet'],
  ['the server is off: switch it on, or try again', 'off'],
  ['the server did not go off, and runs on', 'runs'],
  // of one that waited in the rescue system before
  ["the server's own system runs", 'runs'],
  ['the server may be off: ', 'unsure'],
  ['the server still waits in the rescue system', null],
  ['the server was left in the rescue system', null],
  ['it runs a system that meshi does not know', null],
  // of one that was started, and answers nothing: the message says what to do
  ['the server is on and answers nothing', null],
];

/** The end of a server that did not go off (stillRuns and cannotFollow in internal/controller/shutdown.go); null for any other. */
export function shutdownEnd(op: Operation): ShutdownEnd | null {
  if (op.action !== 'acquire-rescue' || op.state !== 'Failed') return null;
  const { message } = op;
  if (/ so (?:meshi cannot see whether its system shuts down|its system cannot be shut down first): /.test(message)) return 'refused';
  if (!/ was asked to shut down, (?:but the provider did not say that it took .+: it |and )?(?:still ran|answered nothing) \d+ minutes later/.test(message)) return null;
  // meshi's word at the end counts, after what the message quotes of others
  const cleanup = message.slice(message.lastIndexOf('; cleanup') + 1);
  const left = LEFT.find(([said]) => cleanup.includes(said));
  return left ? left[1] : 'unsure';
}

/** Whether meshi watches a server that it asked to shut down, and starts it again if it goes off: the cleanup of one that did not in time. */
export function isWatched(op: Operation): boolean {
  return op.action === 'acquire-rescue' && op.state === 'Running' && op.cleanup && op.progress.startsWith('the server was asked to shut down: meshi watches it until ');
}

/** What cancelling does not take back: the server may have been asked to shut down already. "" outside of that step. */
export function shutdownCancelSentence(op: Operation, host: Pick<HostDetail, 'rescue'>): string {
  if (op.action !== 'acquire-rescue' || op.cleanup || op.step !== 'shut-down') return '';
  return mayBeInRescue(host)
    ? 'The server may have been asked to shut down already, and that cannot be taken back: if it goes off, it stays off.'
    : 'The server may have been asked to shut down already, and that cannot be taken back. meshi watches it for up to 30 minutes after that, and starts it from its disks if it goes off.';
}
