// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Servers that wait in the ISP's rescue system (docs/hosts.md, "A server
// that waits in the rescue system").

import { RESCUE_STATES, type AcquireRescueParams, type Host, type HostAction, type RescueState } from '../api/types';
import type { Tone } from '../components/ui/tones';
import { isNotAcquired } from './acquisition';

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

/** Why a server that waits is ready for an install, of the condition DisksFree: empty disks, or somebody decided about them, or the account's rule for new servers. */
const INSTALLABLE = ['Blank', 'Freed', 'Policy', 'Decided'];

/** Whether somebody decided to keep the data and to replace the system alone, which needs an old system that shut down. */
function keepsSystem({ disks }: Pick<Host, 'disks'>): boolean {
  return disks?.free?.reason === 'KeepsData' && disks.way === 'keep';
}

/**
 * Whether somebody still decides about a server's disks once it waits in the
 * rescue system, for its host to be Available where the account requires that:
 * 'yes', 'no', or 'perhaps' where nobody has looked at them. 'again' where its
 * data is to be kept: that is decided, and the host is Available there once its
 * old system shut down for the move (keepsDataText). What the account's rule for new
 * servers decided holds for a move as long as the server waits there: once its own
 * system ran again, nobody has seen what became of that.
 */
export function decidesThen(host: Pick<Host, 'disks'> & Partial<Pick<Host, 'rescue'>>): 'yes' | 'no' | 'perhaps' | 'again' {
  const reason = host.disks?.free?.reason ?? '';
  if (keepsSystem(host)) return 'again';
  if (reason === 'Policy' && !waitsInRescue({ rescue: host.rescue ?? null })) return 'yes';
  if (INSTALLABLE.includes(reason) || reason === 'KeepsData') return 'no';
  return reason === '' || reason === 'NotLooked' ? 'perhaps' : 'yes';
}

/**
 * Whether what the account's rule for new servers decided holds on where a person has
 * the server moved there again, as ranInBetween in internal/controller/stay.go: of one
 * that is off nobody knows whether its own system ran before that.
 */
export function ruleHoldsOn(host: Pick<Host, 'rescue' | 'power'>): boolean {
  return waitsInRescue(host) && host.power !== 'off';
}

/** decidesThen for a server that a person has moved there, or moved again. */
export function decidesAfterMove(host: Pick<Host, 'disks' | 'rescue' | 'power'>): ReturnType<typeof decidesThen> {
  return host.disks?.free?.reason === 'Policy' && !ruleHoldsOn(host) ? 'yes' : decidesThen(host);
}

/** Whether an install that keeps the data starts in the rescue system that the server waits in: its old system shut down before, as v1alpha1.KeepsThere. */
export function keepsThere(host: Pick<Host, 'rescue'>): boolean {
  return waitsInRescue(host) && host.rescue?.clean === true;
}

/** What a person does with a server whose old system has to run once more before its data can be kept, as v1alpha1.ThenInstall. */
const THEN_INSTALL =
  "start it from its disks, and install once its system runs: the install shuts it down cleanly itself. Where the account's key does not get in there, have it wait in the rescue system again first, without a reset";

/**
 * Why an install that keeps the data could not start in the rescue system that the
 * server is in, whatever was decided about its disks, and what a person does then,
 * as v1alpha1.WaitingKeepWhy; '' where it could, and of a server that is not there.
 */
export function whyNotThere(host: Pick<Host, 'rescue'>): string {
  if (!stillInRescue(host) || keepsThere(host)) return '';
  switch (host.rescue?.clean) {
    case true:
      return `the rescue system that it is in is not ready for an install: have it wait there again, then install; or ${THEN_INSTALL}`;
    case false:
      return `its old system was not shut down cleanly, as it was reset, or its power cut, while it ran: ${THEN_INSTALL}`;
  }
  return `nobody knows whether its old system was shut down cleanly: ${THEN_INSTALL}`;
}

/** How the reason begins where an earlier install may have left the disks half-written, as v1alpha1.ThenOffAndInstall: nothing starts such a server from them. */
const HALF_WRITTEN = 'an earlier install may have left its disks half-written';

/** Why an install that keeps the data cannot start in the rescue system, and what a person does then, from what the condition DisksFree says (hostdisks.Free); '' where it can. */
export function whyNotKept(message: string | undefined): string {
  const [, why = ''] = (message ?? '').split(' cannot start in the rescue system: ');
  return why;
}

/**
 * Whether the install that somebody decided on, one that keeps the data, cannot
 * start in the rescue system that the server is in (v1alpha1.WaitingKeepProblem).
 * Not of a host held for an install: one that failed while it wrote goes on in
 * ump's rescue system.
 */
export function cannotKeepThere(host: Pick<Host, 'disks' | 'hold' | 'rescue'>): boolean {
  if (!keepsSystem(host) || host.hold?.reason === 'Install' || !stillInRescue(host)) return false;
  return !keepsThere(host) || whyNotKept(host.disks?.free?.message) !== '';
}

/**
 * That an install which keeps the data can start once a server that waits runs its
 * own system again, which it shuts down first; without a full stop. '' where nobody
 * decided on that, where the host is not acquired, and where an install before may
 * have left the disks half-written: that server is not ready for an install then.
 */
export function keepsFromDisksText(host: Pick<Host, 'acquisition' | 'disks' | 'hold'>): string {
  if (!keepsSystem(host) || isNotAcquired(host.acquisition.state) || host.hold?.reason === 'Install') return '';
  if (whyNotKept(host.disks?.free?.message).startsWith(HALF_WRITTEN)) return '';
  return "An install that keeps its data can start once the old system runs and lets the account's key in";
}

/** Whether the server was left in the rescue system once: status.waiting speaks of it. */
function wasThere(host: InRescue): boolean {
  return host.rescue !== null && !neverThere(host);
}

/**
 * What a move needs for an install that keeps the data to start there afterwards.
 * Of a server that was there before, the system that shuts down for the move counts
 * as its old one only where meshi knows that by its host key, as runsUnplaced in
 * internal/controller/shutdown.go.
 */
export function shutsDownFor(host: InRescue): string {
  return wasThere(host) ? 'meshi finds its old system by the host key, and that shuts down for it' : 'the server shuts down for it';
}

/**
 * What to say of a server whose data is to be kept where somebody may move it to
 * the rescue system, or did: whether an install can start there, and that it needs
 * no move. '' of every other, and of one that answers there where it can.
 */
export function keepsDataText(host: Pick<Host, 'acquisition' | 'disks' | 'hold' | 'rescue' | 'power'>): string {
  if (!keepsSystem(host) || host.hold?.reason === 'Install') return '';
  if (cannotKeepThere(host)) {
    // why, and what to do, as the condition says it
    const said = host.disks?.free?.message ?? '';
    return `${said.charAt(0).toUpperCase()}${said.slice(1)}.`;
  }
  if (stillInRescue(host) && host.rescue?.state !== 'NoAnswer') return '';
  // (nobody knows which system runs, if any: the install asks that one first)
  const can = isNotAcquired(host.acquisition.state) ? 'Once it is acquired or accepted, it can' : 'It can';
  const asItIs = rescueUnknown(host) || stillInRescue(host) ? '' : ` ${can} be installed as it is, without a move to the rescue system.`;
  if (host.power === 'off') {
    return `Its data is to be kept.${asItIs} The server is off, so that nobody would know there how its old system ended: after the move no install that keeps the data can start, until the server has run from its disks once more.`;
  }
  const again = 'it has to start from its disks once more before the install.';
  if (host.rescue?.state === 'NoAnswer') {
    return `Its data is to be kept. Nothing answers in the rescue system now: once that answers again, an install can start there without a move. After a move one can start there if that system is found again, or if ${shutsDownFor(host)}. Otherwise, or where the old system is reset, ${again}`;
  }
  const reset = wasThere(host) ? 'Otherwise, or where it is reset,' : 'Where it is reset instead,';
  return `Its data is to be kept.${asItIs} After the move an install can start from the rescue system, if ${shutsDownFor(host)}. ${reset} ${again}`;
}

/**
 * Whether an Available host stays so when its account comes to require the
 * rescue system: its server waits there, nobody is to decide about its disks
 * first, and an install as it was decided can start there, as installableFrom in
 * api/v1alpha1/inrescue.go.
 */
export function readyToInstall(host: Pick<Host, 'rescue' | 'disks'>): boolean {
  if (host.rescue?.state !== 'Ready') return false;
  const decides = decidesThen(host);
  return decides === 'no' || (decides === 'again' && keepsThere(host));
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
 * stays. install is what keepsFromDisksText says of it.
 */
export function leavesRescue(host: Pick<Host, 'rescue' | 'power'>, action: HostAction, install = ''): string {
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
      return `${there}: it starts from its disks${!waits ? '' : install ? `. ${install}` : ', and is not ready for an install then'}.`;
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
