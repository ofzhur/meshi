// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The actions that switch or restart a server, and what is in their way.

import type { HostAction, HostDetail } from '../api/types';
import { isOperationActive } from './status';

export const POWER: HostAction[] = ['power-on', 'power-off', 'power-off-hard', 'reboot', 'reset'];

/** Why an operation cannot be asked for while another one waits or runs. */
export const BUSY = 'An operation is running on this host';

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
  if (isOperationActive(host.lastOperation?.state)) return BUSY;
  if (!host.accountCapabilities.includes('power')) return "The account's provider cannot switch power";
  if (host.phase === 'Claimed' && !canForce) {
    return `Claimed by ${claimedBy(host)}: power actions need force, and force needs the permission hosts.force`;
  }
  return undefined;
}
