// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The actions that switch or restart a server, and what is in their way.

import type { Host, HostAction, HostDetail } from '../api/types';
import { isOperationActive } from './status';

export const POWER: HostAction[] = ['power-on', 'power-off', 'power-off-hard', 'reboot', 'reset'];

const BUSY = 'An operation is running on this host';
/** A move whose turn has not come runs nothing, for hours on an account with an hourly limit: it can be withdrawn. */
const MOVE_WAITS = 'A move to the rescue system waits for its turn: cancel it first';

/** Why no operation can be asked for now: another one waits or runs; undefined where none does. */
export function busyProblem({ lastOperation: op }: Pick<Host, 'lastOperation'>): string | undefined {
  if (!isOperationActive(op?.state)) return undefined;
  return op?.action === 'acquire-rescue' && op.state === 'Pending' ? MOVE_WAITS : BUSY;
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
  const busy = busyProblem(host);
  if (busy) return busy;
  if (!host.accountCapabilities.includes('power')) return "The account's provider cannot switch power";
  if (host.phase === 'Claimed' && !canForce) {
    return `Claimed by ${claimedBy(host)}: power actions need force, and force needs the permission hosts.force`;
  }
  return undefined;
}
