// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The actions that switch or restart a server, and what is in their way.

import type { Host, HostAction, HostDetail } from '../api/types';
import { newServerWaits } from './newServers';
import { ownMoveWaits } from './returns';
import { isOperationActive } from './status';

export const POWER: HostAction[] = ['power-on', 'power-off', 'power-off-hard', 'reboot', 'reset'];

const BUSY = 'An operation is running on this host';
/** A move whose turn has not come runs nothing, for hours on an account with an hourly limit: it can be withdrawn. */
const MOVE_WAITS = 'A move to the rescue system waits for its turn: cancel it first';
/** The same of those that meshi asked for by itself, for what does not take their place. */
const RETURN_WAITS = 'The server restarted, and meshi moves it back to the rescue system: cancel that first, or wait for it';
const NEW_WAITS = 'It is a new server, and meshi moves it to the rescue system by itself: cancel that first, or wait for it';

/**
 * Why no operation can be asked for now: another one waits or runs; undefined
 * where none does. takesPlace is for what the API runs in the place of a move
 * that meshi asked for by itself and that has not started: a move, a power
 * action, an install, a hold, and the host's login.
 */
export function busyProblem(host: Pick<Host, 'lastOperation'>, takesPlace = false): string | undefined {
  const { lastOperation: op } = host;
  if (!isOperationActive(op?.state)) return undefined;
  if (ownMoveWaits(host)) return takesPlace ? undefined : newServerWaits(host) ? NEW_WAITS : RETURN_WAITS;
  return op?.action === 'acquire-rescue' && op.state === 'Pending' ? MOVE_WAITS : BUSY;
}

/** Whether a cluster claimed a host: its phase says so only while its account lists the server. */
export function isClaimed(host: Pick<Host, 'consumer'>): boolean {
  return Boolean(host.consumer);
}

/** Who claimed a host, for the sentences about force. */
export function claimedBy(host: HostDetail): string {
  return host.consumer ? `${host.consumer.kind} ${host.consumer.namespace}/${host.consumer.name}` : 'a cluster';
}

/**
 * Why a host takes no power action from somebody who may operate it;
 * undefined when nothing the UI can see is in the way. canForce says whether
 * they hold hosts.force: power actions on a claimed host need it.
 */
export function powerProblem(host: HostDetail, canForce: boolean): string | undefined {
  const busy = busyProblem(host, true);
  if (busy) return busy;
  if (!host.accountCapabilities.includes('power')) return "The account's provider cannot switch power";
  if (isClaimed(host) && !canForce) {
    return `Claimed by ${claimedBy(host)}: power actions need force, and force needs the permission hosts.force`;
  }
  return undefined;
}
