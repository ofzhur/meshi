// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// New servers that meshi moves into the ISP's rescue system by itself
// (docs/hosts.md, "A new server that meshi moves there by itself"). What meshi
// does with one ends with the first thing that somebody does with it.

import type { Host, HostAction, Operation } from '../api/types';
import { endsReturn, isOwnMove, selectionEndsReturns, takesReturn } from './returns';
import { movesToRescue, waitsInRescue } from './waiting';

/** Whether an operation is a move of a new server that meshi asked for by itself, as v1alpha1.IsNewServerMove. */
export function isNewServerMove(op: Pick<Operation, 'action' | 'requestedBy' | 'reason'> | null): boolean {
  return isOwnMove(op) && op?.reason === 'new server';
}

/** Whether such a move is asked for and has not started. */
export function newServerWaits({ lastOperation: op }: Pick<Host, 'lastOperation'>): boolean {
  return isNewServerMove(op) && op?.state === 'Pending';
}

/** Whether meshi moves the host's server there as a new one, now or once it is its turn. */
export function movesNewServer(host: Pick<Host, 'rescue' | 'lastOperation'>): boolean {
  return movesToRescue(host) && isNewServerMove(host.lastOperation);
}

/** Whether a host's server is a new one that nobody used, as v1alpha1.CameNew. */
export function isNewServer({ acquisition }: Pick<Host, 'acquisition'>): boolean {
  return acquisition.arrival === 'New';
}

type Newcomer = Pick<Host, 'acquisition' | 'rescue' | 'lastOperation'>;

/** Whether meshi goes on to move such a server there: it does not wait there yet, and no move of it runs. */
export function newServerComes(host: Newcomer): boolean {
  if (!isNewServer(host) || waitsInRescue(host)) return false;
  return !movesToRescue(host) || newServerWaits(host);
}

/** Whether such a server waits for somebody: it is off, and meshi switches none on. */
export function newServerOff(host: Newcomer & Pick<Host, 'power'>): boolean {
  return host.power === 'off' && newServerComes(host) && !newServerWaits(host);
}

/** What cancelling the move of a new server means. */
export const CANCELLED_NEW_SERVER = 'meshi does not try it again with this server then: its fresh system runs, and you decide.';

/** What somebody does with a host: an action, or what its page has besides. */
export type Doing = HostAction | 'maintenance' | 'login' | 'archive';

/** What takes the server out of meshi's hands, for good, as arrivalOver in internal/controller/new_servers.go: every action that uses it, and what else says that somebody has plans for it. A move and an install have words of their own (takesNewServer). */
const TAKES_NEW: Doing[] = ['power-on', 'power-off', 'power-off-hard', 'reboot', 'reset', 'hold', 'accept', 'set-rdns', 'maintenance', 'login', 'archive'];

/** What somebody ends who does that with such a server; '' where meshi does nothing with it by itself. */
export function endsNewServer(host: Newcomer, action: Doing): string {
  return TAKES_NEW.includes(action) && newServerComes(host) ? 'It is a new server: meshi does not move it to the rescue system by itself then.' : '';
}

/** What becomes of what meshi does with such a server once somebody asks for a move of their own, or for an install; '' where that is nothing. */
export function takesNewServer(host: Newcomer, asked: 'wait' | 'back' | 'install'): string {
  if (!newServerComes(host)) return '';
  const taken = `It is a new server that meshi moves to the rescue system by itself. ${asked === 'install' ? 'The install' : 'This'} takes the place of that`;
  return asked === 'wait' ? `${taken}, and you decide about its disks.` : `${taken}: meshi does not move it there by itself then.`;
}

/** The same for a selection of hosts, and where the moves of them that wait are withdrawn: how many of them meshi leaves to a person then. */
export function selectionEndsNewServers(hosts: Newcomer[], action: Doing | 'withdraw'): string {
  const n = hosts.filter((h) => (action === 'withdraw' ? newServerWaits(h) : endsNewServer(h, action) !== '')).length;
  if (n === 0) return '';
  const who = n === hosts.length ? (n === 1 ? 'It is a new server' : 'They are new servers') : `${n} of them ${n === 1 ? 'is a new server' : 'are new servers'}`;
  return `${who}: meshi does not move ${n === 1 ? 'it' : 'them'} to the rescue system by itself then, and you decide.`;
}

/** What somebody ends with an action of what meshi does with the server by itself: a move back, or that of a new server; '' where that is nothing. */
export function endsOwnMove(host: Parameters<typeof endsReturn>[0] & Newcomer, action: HostAction): string {
  return endsReturn(host, action) || endsNewServer(host, action);
}

/** What becomes of it once somebody asks for a move of their own, or for an install; '' where that is nothing. */
export function takesOwnMove(host: Newcomer, asked: 'wait' | 'back' | 'install'): string {
  return takesReturn(host, asked) || takesNewServer(host, asked);
}

/** What somebody ends of it for a selection of hosts, and where the moves of them that wait are withdrawn. */
export function selectionEndsOwnMoves(hosts: (Parameters<typeof endsReturn>[0] & Newcomer)[], action: HostAction | 'withdraw'): string {
  return [selectionEndsReturns(hosts, action), selectionEndsNewServers(hosts, action)].filter(Boolean).join(' ');
}
