// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { Tone } from '../components/ui/tones';
import type { Account, HostAction, HostPhase, Operation, OperationState, Permission, PowerState } from '../api/types';

export const PHASE_TONE: Record<HostPhase, Tone> = {
  Pending: 'info',
  Available: 'success',
  Maintenance: 'warning',
  Held: 'fuchsia',
  Claimed: 'violet',
  Missing: 'danger',
  Archived: 'neutral',
};

export const PHASE_HELP: Record<HostPhase, string> = {
  Pending: 'Listed; its details were not read yet, or its acquisition keeps it from being Available',
  Available: 'Ready to be claimed by a cluster',
  Maintenance: 'Held back by an operator',
  Held: 'Left alone, so that nothing is installed on it, or kept after an install; no cluster claims it until someone releases it',
  Claimed: 'In use by a Cluster API machine',
  Missing: "The account's last listing did not have it",
  Archived: 'Decommissioned by a person; counted nowhere until restored',
};

export const POWER_TONE: Record<PowerState, Tone> = { on: 'success', off: 'neutral', unknown: 'warning' };

export const OPERATION_TONE: Record<OperationState, Tone> = {
  Pending: 'info',
  Running: 'accent',
  Succeeded: 'success',
  Failed: 'danger',
};

export const ACTION_LABEL: Record<HostAction, string> = {
  refresh: 'Refresh',
  inspect: 'Inspect',
  acquire: 'Acquire',
  'acquire-rescue': 'Acquire through rescue',
  accept: 'Accept',
  'power-on': 'Power on',
  'power-off': 'Power off',
  'power-off-hard': 'Power off (hard)',
  reboot: 'Reboot',
  reset: 'Reset',
  'set-rdns': 'Set reverse DNS',
  hold: 'Leave alone',
  release: 'Release',
  install: 'Install',
};

/** What an action does, for confirmations. */
export const ACTION_HELP: Record<HostAction, string> = {
  refresh: "Reads the provider's details and hardware of the host again.",
  inspect: 'Logs in over SSH, reads the hardware and looks at what is on the disks, with commands that only read.',
  acquire:
    "Logs in over SSH, reads the hardware, the disks' health and what is on the disks with commands that only read, and checks the hardware against what the provider says. Where the account's acquisition is on, a host it finds something wrong with, also an Available one, is Pending until an acquisition finds it in order or someone accepts it.",
  'acquire-rescue':
    "Restarts the server into the ISP's rescue system, reads the hardware, the disks' health and what is on the disks there as root, and starts the server from its disks again.",
  accept: 'Takes the host as it is: it counts as acquired without an acquisition that went through.',
  'power-on': 'Switches the server on.',
  'power-off': 'Asks the operating system to shut down (ACPI).',
  'power-off-hard': 'Cuts the power at once, as pulling the plug. Unsaved data is lost.',
  reboot: 'Asks the operating system to restart (ACPI).',
  reset: 'Resets the server at once, as pressing the reset button. Unsaved data is lost.',
  'set-rdns': "Sets or removes the reverse DNS (PTR) entry of one of the host's addresses at the ISP.",
  hold: 'Nothing is installed on it, whatever else is asked, until someone releases it. It stays in the inventory, and you can still look at it and restart it.',
  release: 'Ends the hold: from then on the host is used as every other one. The server and its disks stay as they are.',
  install:
    "Installs an operating system: meshi looks at the disks again, restarts the server into the ISP's rescue system, checks the disks once more against the decision about them, writes the new system and starts it. Afterwards the host is held until someone releases it.",
};

export function isOperationActive(state: OperationState | undefined): boolean {
  return state === 'Pending' || state === 'Running';
}

/** The permission an action needs besides hosts.operate, as the API's action table says; null for none. */
export const ACTION_PERMISSION: Record<HostAction, Permission | null> = {
  refresh: null,
  inspect: null,
  acquire: null,
  'acquire-rescue': 'hosts.update',
  accept: 'hosts.update',
  'power-on': null,
  'power-off': null,
  'power-off-hard': null,
  reboot: null,
  reset: null,
  'set-rdns': 'hosts.update',
  hold: 'hosts.update',
  release: 'hosts.install',
  install: 'hosts.install',
};

/** Whether an operation of several steps is under way (forward or its cleanup), as v1alpha1.StepsActive. */
export function stepsActive(op: Operation | null | undefined): boolean {
  return op?.state === 'Running' && op.step !== '';
}

/**
 * Whether an operation may be cancelled: a request that waits, or an
 * operation of several steps that runs and does not clean up. A running
 * operation of one step runs to its end; a cleanup cannot be cancelled.
 */
export function isCancellable(op: Operation | null | undefined): boolean {
  if (!op) return false;
  return op.state === 'Pending' || (stepsActive(op) && !op.cleanup);
}

/** Where an operation of several steps is: "step 2 of 5: copy", "cleaning up, 1 of 2: disarm"; '' otherwise. */
export function stepText(op: Operation): string {
  if (!stepsActive(op)) return '';
  const place = op.stepIndex > 0 && op.stepCount > 0 ? `${op.stepIndex} of ${op.stepCount}` : '';
  if (op.cleanup) return place ? `cleaning up, ${place}: ${op.step}` : `cleaning up: ${op.step}`;
  return place ? `step ${place}: ${op.step}` : `step ${op.step}`;
}

export type AccountState = 'paused' | 'error' | 'failing' | 'synced' | 'pending';

/** One state of an account for its badge. */
export function accountState(a: Account): AccountState {
  if (a.paused) return 'paused';
  if (!a.ready) return a.lastSyncAttempt || a.message ? 'error' : 'pending';
  if (!a.synced) return a.lastSyncAttempt ? 'failing' : 'pending';
  return 'synced';
}

export const ACCOUNT_STATE: Record<AccountState, { label: string; tone: Tone }> = {
  paused: { label: 'Paused', tone: 'neutral' },
  error: { label: 'Not ready', tone: 'danger' },
  failing: { label: 'Sync failing', tone: 'warning' },
  synced: { label: 'Synced', tone: 'success' },
  pending: { label: 'Waiting for first sync', tone: 'info' },
};
