// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Servers that wait in the ISP's rescue system (docs/hosts.md, "A server
// that waits in the rescue system").

import type { AcquireRescueParams, Host, HostAction, RescueState } from '../api/types';
import type { Tone } from '../components/ui/tones';

/** What becomes of a server at the end of an acquisition through the rescue system. */
export type RescueThen = NonNullable<AcquireRescueParams['then']>;

type InRescue = Pick<Host, 'rescue'>;

/** Whether the server was left in the rescue system, and nothing says that it left that, as v1alpha1.WaitsInRescue. */
export function waitsInRescue(host: InRescue): boolean {
  return host.rescue?.state === 'Ready' || host.rescue?.state === 'NoAnswer';
}

/**
 * Whether the server is in a rescue system as far as meshi knows, also where it
 * is not ready for anything there, as v1alpha1.StillInRescue: it can be started
 * from its disks.
 */
export function stillInRescue(host: InRescue): boolean {
  return waitsInRescue(host) || (host.rescue?.state === 'NotThere' && host.rescue.runs === 'Rescue');
}

/** Whether nobody knows which system the server runs, and nobody asked for its own one: it may be in the rescue system. */
export function rescueUnknown(host: InRescue): boolean {
  return host.rescue?.state === 'NotThere' && host.rescue.runs === 'Unknown';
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
  NoAnswer: 'does not answer',
  NotThere: 'not there',
};

export const RESCUE_TONE: Record<RescueState, Tone> = { Ready: 'success', NoAnswer: 'warning', NotThere: 'neutral' };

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
