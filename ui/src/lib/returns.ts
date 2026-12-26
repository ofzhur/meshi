// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Servers that restarted while they waited in the ISP's rescue system, and that
// meshi moves back there by itself (docs/hosts.md, "When a server that waits
// restarts").

import type { Account, Host, HostAction, Operation } from '../api/types';
import { leavesRescue, movesToRescue, placeInLine, rescueRequired, waitsInRescue } from './waiting';

/** How often meshi moves a server back by itself within RETURNS_WITHIN_HOURS, as MaxReturns in api/v1alpha1/returns.go; a test holds the two together. */
export const MAX_RETURNS = 3;
export const RETURNS_WITHIN_HOURS = 24;

/** What a host says of a server that restarted while it waited, as v1alpha1.OwnRunsText: what became of its move back follows it. */
const OWN_RUNS = 'it restarted: its own system runs again';

/** Who the operations are requested by that meshi asks for by itself. */
const MESHI = 'meshi';

/** Whether an operation is a move that meshi asked for by itself, as v1alpha1.IsOwnMove: back, or of a new server (newServers.ts). */
export function isOwnMove(op: Pick<Operation, 'action' | 'requestedBy'> | null): boolean {
  return op?.action === 'acquire-rescue' && op.requestedBy === MESHI;
}

/** Whether such a move is asked for and has not started, as v1alpha1.OwnMoveAsked: what somebody asks for takes its place. */
export function ownMoveWaits({ lastOperation: op }: Pick<Host, 'lastOperation'>): boolean {
  return isOwnMove(op) && op?.state === 'Pending';
}

/** Whether an operation is a move back that meshi asked for by itself, as v1alpha1.IsReturn. */
export function isReturn(op: Pick<Operation, 'action' | 'requestedBy' | 'reason'> | null): boolean {
  return isOwnMove(op) && op?.reason !== 'new server';
}

/**
 * Whether such a move back is asked for and has not started: a move, a power
 * action, an install or a hold that somebody asks for takes its place.
 */
export function returnWaits({ lastOperation: op }: Pick<Host, 'lastOperation'>): boolean {
  return isReturn(op) && op?.state === 'Pending';
}

/** How often meshi moved the server back by itself within the last 24 hours. */
function movedBack({ rescue }: Pick<Host, 'rescue'>, now: number): number {
  return (rescue?.returns ?? []).filter((at) => now - Date.parse(at) < RETURNS_WITHIN_HOURS * 3600_000).length;
}

/** What a server that waits does after a restart, and what meshi does then: nothing where somebody has the server, or asked for the restart. A new one has to prove again that nobody has used it (beginNewAgain in internal/controller/returns.go). */
export function afterRestart(
  host: Pick<Host, 'acquisition' | 'conditions' | 'phase' | 'rescue' | 'disks'>,
  account: Pick<Account, 'paused'> | undefined,
  now: number = Date.now(),
): string {
  const starts = 'After a restart it starts from its disks';
  if (!rescueRequired(host) || !['Available', 'Pending'].includes(host.phase)) return `${starts}.`;
  if (account?.paused) return `${starts}, and meshi does not move it back while its account is paused.`;
  // (also where that decision ran out, or no longer fits the disks)
  if (host.disks?.way === 'keep' || host.disks?.free?.reason === 'KeepsData') return `${starts}, and meshi does not move it back: its data is to be kept.`;
  if (host.rescue?.ownSystemKnown === false) {
    return `${starts}, and meshi does not move it back: it did not see the host keys of that system as it shut the server down.`;
  }
  const times = movedBack(host, now);
  if (times >= MAX_RETURNS) return `${starts}. meshi moved it back ${MAX_RETURNS} times within ${RETURNS_WITHIN_HOURS} hours: the next time you decide.`;
  const proves = host.acquisition.arrival === 'New' ? ', and its log proves that nobody has logged in since' : '';
  return `${starts}. Where nobody asked meshi for that restart${proves}, meshi moves it back, at most ${MAX_RETURNS} times a day${times ? ` (${times} so far)` : ''}.`;
}

/** Whether a server restarted while it waited, and meshi has yet to say whether it moves it back. */
export function returnUndecided({ rescue }: Pick<Host, 'rescue'>): boolean {
  return rescue?.undecided ?? false;
}

/** Whether meshi said why it does not move such a server back, or that its move did not go through: that is the end of it. */
export function returnDecided({ rescue }: Pick<Host, 'rescue'>): boolean {
  return rescue?.state === 'NotThere' && rescue.message.startsWith(`${OWN_RUNS}; `);
}

/** Whether meshi moves the host's server back by itself, now or once it is its turn. */
export function movesBack(host: Pick<Host, 'rescue' | 'lastOperation'>): boolean {
  return movesToRescue(host) && isReturn(host.lastOperation);
}

/** Which move back of the day this is: those that began within the last 24 hours, and the one that waits. */
export function returnOfToday(host: Pick<Host, 'rescue' | 'lastOperation'>, now: number = Date.now()): number {
  return Math.max(1, movedBack(host, now) + (returnWaits(host) ? 1 : 0));
}

/** What meshi does with such a server, after the word that it restarted: "meshi moves it back: 2 moves are before it (1 of 3 today)". */
export function returnText(host: Pick<Host, 'rescue' | 'lastOperation'>, now?: number): string {
  const place = placeInLine(host);
  return `meshi moves it back${returnWaits(host) ? (place ? `: ${place}` : '') : ' now'} (${returnOfToday(host, now)} of ${MAX_RETURNS} today)`;
}

/** What cancelling a move back means, which ends what meshi does with the server by itself. */
export const CANCELLED_RETURN = 'meshi does not move it back again by itself then: its old system runs, and you decide.';

/** What takes the place of a move back, or has the server start from its disks. */
const ENDS_RETURN: HostAction[] = ['power-on', 'power-off', 'power-off-hard', 'reboot', 'reset', 'hold'];

/** What endsReturn asks of a host. */
type MayReturn = Pick<Host, 'conditions' | 'phase' | 'rescue' | 'lastOperation' | 'power'>;

/**
 * What somebody ends with a power action, or who leaves the server alone: that
 * meshi moves it back by itself, now or after its next restart. '' where meshi
 * would not do that anyway, and where the action does nothing to the server.
 */
export function endsReturn(host: MayReturn, action: HostAction): string {
  if (!ENDS_RETURN.includes(action)) return '';
  if (returnWaits(host)) return 'This takes the place of the move that waits, and meshi does not move the server back by itself then.';
  if (returnUndecided(host)) return 'meshi does not move it back by itself then.';
  if (action === 'hold' || !waitsInRescue(host) || !rescueRequired(host)) return '';
  if (action === 'power-on' && leavesRescue(host, action) === '') return '';
  return 'meshi does not move it back by itself then, as somebody asked for this.';
}

/**
 * What becomes of the move back of a server that restarted once somebody asks for
 * a move of their own, which leaves the server there or starts it from its disks
 * again, or for an install. '' where meshi moves nothing back, and where they ask
 * for that move before meshi does.
 */
export function takesReturn(host: Pick<Host, 'rescue' | 'lastOperation'>, asked: 'wait' | 'back' | 'install'): string {
  const restarted = 'It restarted while it waited in the rescue system.';
  if (returnWaits(host)) {
    const taken = `${restarted} ${asked === 'install' ? 'The install' : 'This'} takes the place of the move back that meshi asked for by itself`;
    return asked === 'wait' ? `${taken}.` : `${taken}, and meshi does not move it back then.`;
  }
  return returnUndecided(host) && asked !== 'wait' ? `${restarted} meshi does not move it back by itself then.` : '';
}

/**
 * The same for a selection of hosts, and where the moves of them that wait are
 * withdrawn: how many servers meshi does not move back by itself then.
 */
export function selectionEndsReturns(hosts: MayReturn[], action: HostAction | 'withdraw'): string {
  const n = hosts.filter((h) => (action === 'withdraw' ? returnWaits(h) : endsReturn(h, action) !== '')).length;
  if (n === 0) return '';
  const one = n === 1;
  const all = n === hosts.length;
  if (action === 'withdraw') {
    const who = all ? (one ? 'It' : 'They') : `${n} of them`;
    return `${who} restarted while ${one ? 'it' : 'they'} waited there, and meshi asked for the move back by itself. It does not ask again: ${one ? 'its old system runs' : 'their old systems run'}, and you decide.`;
  }
  return `meshi does not move ${all ? (one ? 'it' : 'them') : `${n} of them`} back to the rescue system by itself then.`;
}
