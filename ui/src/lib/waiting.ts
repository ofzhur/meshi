// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Servers that wait in the ISP's rescue system (docs/hosts.md, "A server
// that waits in the rescue system").

import { RESCUE_STATES, type AcquireRescueParams, type Host, type HostAction, type RescueState } from '../api/types';
import type { Tone } from '../components/ui/tones';

/** What becomes of a server at the end of an acquisition through the rescue system. */
export type RescueThen = NonNullable<AcquireRescueParams['then']>;

type InRescue = Pick<Host, 'rescue'>;

/**
 * Whether the host's account requires that its server waits in the rescue
 * system, as v1alpha1.InRescueCondition: only hosts of such an account have the
 * condition InRescue, and none of them is Available elsewhere.
 */
export function rescueRequired(host: Pick<Host, 'conditions'>): boolean {
  return host.conditions.some((c) => c.type === 'InRescue');
}

/** Why a server that waits is ready for an install, of the condition DisksFree: empty disks, or somebody decided about them. */
const INSTALLABLE = ['Blank', 'Freed', 'Decided'];

/**
 * Whether somebody still decides about a server's disks once it waits in the
 * rescue system, for its host to be Available where the account requires that:
 * 'yes', 'no', or 'perhaps' where nobody has looked at them. 'again' where its
 * data is to be kept: no host is Available with that decision.
 */
export function decidesThen({ disks }: Pick<Host, 'disks'>): 'yes' | 'no' | 'perhaps' | 'again' {
  const reason = disks?.free?.reason ?? '';
  if (reason === 'KeepsData') return 'again';
  if (INSTALLABLE.includes(reason)) return 'no';
  return reason === '' || reason === 'NotLooked' ? 'perhaps' : 'yes';
}

/**
 * Whether the rescue system is no way to the install that somebody decided on:
 * one that keeps the data starts from the system on the disks
 * (v1alpha1.WaitingKeepProblem). Not of a host held for an install: one that
 * failed while it wrote goes on in the rescue system.
 */
export function keepsData(host: Pick<Host, 'disks' | 'hold'>): boolean {
  return decidesThen(host) === 'again' && host.hold?.reason !== 'Install';
}

/** What to say of such a server where somebody may move it to the rescue system, or did; '' of every other. */
export function keepsDataText(host: Pick<Host, 'disks' | 'hold' | 'rescue'>): string {
  if (!keepsData(host)) return '';
  const why =
    'Its data is to be kept: the install for that starts from the system on its disks, not from the rescue system, and the host is not Available there.';
  return stillInRescue(host)
    ? `${why} Start it from its disks and install then, or decide something else about its disks.`
    : `${why} Install without moving it there, or decide something else about its disks.`;
}

/**
 * Whether an Available host stays so when its account comes to require the
 * rescue system: its server waits there, and nobody is to decide about its
 * disks first, as installableFrom in api/v1alpha1/inrescue.go.
 */
export function readyToInstall({ rescue, disks }: Pick<Host, 'rescue' | 'disks'>): boolean {
  return rescue?.state === 'Ready' && INSTALLABLE.includes(disks?.free?.reason ?? '');
}

/** Whether a move that leaves the server in the rescue system is asked for or under way. */
export function movesToRescue(host: InRescue): boolean {
  return host.rescue?.state === 'Moving';
}

/** Where a move is that waits for its turn: "it is next", "3 moves are before it"; '' while none of the host waits. */
export function placeInLine(host: InRescue): string {
  const before = host.rescue?.before ?? null;
  if (before === null) return '';
  return before === 0 ? 'it is next' : `${before} ${before === 1 ? 'move is' : 'moves are'} before it`;
}

/**
 * What a move that waits for its turn waits for, as the queue says it in the
 * operation's message (moveTurn.message in internal/controller/move_queue.go):
 * "meshi moves at most 3 servers of an account at a time"; '' until it did.
 */
export function moveWaitsFor({ lastOperation: op }: Pick<Host, 'lastOperation'>): string {
  if (op?.action !== 'acquire-rescue' || op.state !== 'Pending') return '';
  return /\bmoves? of the account(?: (?:is|are) before it)?: (.+)$/.exec(op.message)?.[1] ?? '';
}

/** Whether nobody ever moved the server there: its account wants it there, and that is all there is to say. */
export function neverThere({ rescue }: InRescue): boolean {
  return rescue?.state === 'NotThere' && !rescue.runs && !rescue.since && !rescue.readyAt;
}

/** Whether a host's page has the panel Rescue system: there is more to say than that nobody moved the server there, or its host waits for that. */
export function showsRescuePanel(host: Pick<Host, 'rescue' | 'phase'>): boolean {
  return host.rescue !== null && (host.phase === 'Pending' || !neverThere(host));
}

/** Whether the server was left in the rescue system, and nothing says that it left that, as v1alpha1.WaitsInRescue. */
export function waitsInRescue(host: InRescue): boolean {
  return host.rescue?.state === 'Ready' || host.rescue?.state === 'NoAnswer';
}

/** Whether runs tells of the server: it does not wait there, or is moved there, and that is what held before. */
function tellsRuns({ rescue }: InRescue): boolean {
  return rescue?.state === 'NotThere' || rescue?.state === 'Moving';
}

/**
 * Whether the server is in a rescue system as far as meshi knows, also where it
 * is not ready for anything there, as v1alpha1.StillInRescue: it can be started
 * from its disks. So it is while a move into a fresh one waits or runs.
 */
export function stillInRescue(host: InRescue): boolean {
  return waitsInRescue(host) || (tellsRuns(host) && host.rescue?.runs === 'Rescue');
}

/**
 * Whether a server is not ready in the rescue system for its account's key
 * alone, as lacksKey in internal/controller/waiting.go: another one, or none
 * that meshi can log in with. meshi goes on looking, and logs in there once the
 * account has the key again that this rescue system lets in.
 */
export function lacksKey({ rescue }: InRescue): boolean {
  return (
    rescue?.state === 'NotThere' &&
    rescue.runs === 'Rescue' &&
    (rescue.message.startsWith('the account has another key now: ') || rescue.message.startsWith('meshi cannot log in to that rescue system any more: '))
  );
}

/** Whether nobody knows which system the server runs, and nobody asked for its own one: it may be in the rescue system. */
export function rescueUnknown(host: InRescue): boolean {
  return tellsRuns(host) && host.rescue?.runs === 'Unknown';
}

/**
 * Whether somebody asked that the server leave the rescue system, and nobody
 * has seen that it did: it may be there still, unless the ISP took a reset, as
 * v1alpha1.OpenToOldKey.
 */
export function mayNotHaveLeft(host: Pick<Host, 'rescue' | 'lastOperation'>): boolean {
  const { rescue, lastOperation: op } = host;
  return tellsRuns(host) && rescue?.runs === 'Leaving' && !(op?.action === 'reset' && op.state === 'Succeeded');
}

/**
 * Whether the server is in the rescue system, or may be, as
 * v1alpha1.MayBeInRescue: an operation that fails or is cancelled does not
 * start it from its disks. So it is while an operation has it restart that
 * found it there.
 */
export function mayBeInRescue(host: InRescue): boolean {
  return stillInRescue(host) || rescueUnknown(host);
}

/**
 * The keys that get in as root to the rescue system that these servers are in:
 * one that is not ready may let in what the account had before.
 */
export function keysThatLetIn(hosts: InRescue[]): string {
  return hosts.every(waitsInRescue) ? "the account's key" : "the account's key, or the one it had before,";
}

export const RESCUE_LABEL: Record<RescueState, string> = {
  Ready: 'ready',
  Moving: 'moving',
  NoAnswer: 'does not answer',
  NotThere: 'not there',
};

/** The same as a filter: of a host whose server nobody moved there, and whose account does not want it there, the API tells no state. */
const RESCUE_FILTER_LABEL: Record<RescueState, string> = { ...RESCUE_LABEL, NotThere: 'not there, though it was or should be' };

/** What the filter of the hosts page has besides the states: hosts whose last move there failed (docs/ui.md). */
export const MOVE_FAILED = 'MoveFailed';

/** The values of that filter, in the order that it offers them. */
export const RESCUE_FILTERS: readonly string[] = [...RESCUE_STATES, MOVE_FAILED];

/** A value of that filter in its list. */
export function rescueFilterLabel(value: string): string {
  return RESCUE_FILTER_LABEL[value as RescueState] ?? rescueLabel(value);
}

export const RESCUE_TONE: Record<RescueState, Tone> = {
  Ready: 'success',
  Moving: 'accent',
  NoAnswer: 'warning',
  NotThere: 'neutral',
};

/** The name of a state, or of the filter for a failed move, also of one a later meshi adds. */
export function rescueLabel(state: string): string {
  if (state === MOVE_FAILED) return 'the move there failed';
  return RESCUE_LABEL[state as RescueState] ?? state;
}

/**
 * What an action does to a server that is in the rescue system, or may be,
 * before somebody confirms it: it leaves that. "" where it is not there, or
 * stays.
 */
export function leavesRescue(host: Pick<Host, 'rescue' | 'power'>, action: HostAction): string {
  if (!mayBeInRescue(host)) return '';
  const waits = waitsInRescue(host);
  const unknown = rescueUnknown(host);
  const there = waits
    ? 'The server waits in the rescue system, and leaves it'
    : unknown
      ? 'The server may be in the rescue system, and leaves it then'
      : 'The server is still in the rescue system, and leaves it';
  switch (action) {
    case 'reboot':
    case 'reset':
      return `${there}: it starts from its disks${waits ? ', and is not ready for an install then' : ''}.`;
    case 'power-off':
    case 'power-off-hard':
      return `${there}: switched on again, it starts from its disks.`;
    case 'power-on':
      if (host.power === 'off') {
        const was = waits ? 'waited' : unknown ? 'may have been left' : 'was left';
        return `The server ${was} in the rescue system, and is off. It starts from its disks now.`;
      }
      if (host.rescue?.state === 'NoAnswer') {
        return 'The server waited in the rescue system, and does not answer there. If it is off, it starts from its disks now.';
      }
      // One that is there, ready or not, is on: that does nothing to it.
      return unknown ? 'The server may be in the rescue system. If it is off, it starts from its disks now.' : '';
  }
  return '';
}

/** The same for a selection: how many of them it takes out. */
export function selectionLeavesRescue(hosts: Pick<Host, 'rescue' | 'power'>[], action: HostAction): string {
  const leaving = hosts.filter((h) => leavesRescue(h, action) !== '');
  const n = leaving.length;
  if (n === 0) return '';
  const one = n === 1;
  const known = leaving.filter(stillInRescue).length;
  // of some of them nobody knows it
  const some = known > 0 && known < n;
  const leave =
    known === 0
      ? `${n} of them may be in the rescue system, and ${one ? 'leaves' : 'leave'} it then`
      : `${n} of them ${one ? 'is' : 'are'} in the rescue system${some ? ', or may be' : ''}, and ${one ? 'leaves' : 'leave'} it`;
  switch (action) {
    case 'power-off':
    case 'power-off-hard':
      return `${leave}: switched on again, ${one ? 'it starts from its' : 'they start from their'} disks.`;
    case 'power-on':
      return `${n} of them ${known === 0 ? 'may have been' : one ? 'was' : 'were'} left in the rescue system${some ? ', or may have been' : ''}. If ${one ? 'it is off, it starts from its' : 'they are off, they start from their'} disks now.`;
  }
  return `${leave}: ${one ? 'it starts from its' : 'they start from their'} disks.`;
}
