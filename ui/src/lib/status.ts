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
  Pending: 'Not ready yet: the words beside it say why',
  Available: 'Free for an install or a cluster; the words beside it say whether its server waits in the rescue system, ready for that',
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
  'give-back': 'Give back',
};

/** What an action does, for confirmations. */
export const ACTION_HELP: Record<HostAction, string> = {
  refresh: "Reads the provider's details and hardware of the host again.",
  inspect: 'Logs in over SSH, reads the hardware and looks at what is on the disks, with commands that only read.',
  acquire:
    "Logs in over SSH, reads the hardware, the disks' health and what is on the disks with commands that only read, and checks the hardware against what the provider says. Where the account's acquisition is on, a host it finds something wrong with, also an Available one, is Pending until an acquisition finds it in order or someone accepts it.",
  'acquire-rescue':
    "Restarts the server into the ISP's rescue system and reads the hardware, the disks' health and what is on the disks there as root. Then the server starts from its disks again, or stays there: you choose.",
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
  'give-back':
    "Stops the system of the cluster that claimed the host, erases what the cluster left on the disks or switches the server off, and ends the claim. meshi asks for it by itself.",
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
  'give-back': 'hosts.install',
};

/** Whether an operation of several steps is under way (forward or its cleanup), as v1alpha1.StepsActive. */
export function stepsActive(op: Operation | null | undefined): boolean {
  return op?.state === 'Running' && op.step !== '';
}

/**
 * Whether an operation may be cancelled: a request that waits, or an
 * operation of several steps that runs and does not clean up. A running
 * operation of one step runs to its end; a cleanup cannot be cancelled, and
 * neither can a give-back: a part of the disks may be erased.
 */
export function isCancellable(op: Operation | null | undefined): boolean {
  if (!op || op.action === 'give-back') return false;
  return op.state === 'Pending' || (stepsActive(op) && !op.cleanup);
}

/**
 * What a step does, as people read it. An install shows where it is in words of
 * its own (INSTALL_GROUPS), and a step that is not here has its name.
 */
const STEP_LABEL: Partial<Record<HostAction, Record<string, string>>> = {
  'acquire-rescue': {
    check: 'checking that it can begin',
    'arm-rescue': 'setting the next start to the rescue system',
    'shut-down': 'shutting the server down',
    'enter-rescue': 'starting the rescue system',
    collect: 'reading the hardware and the disks',
    'leave-rescue': 'setting the next start to the disks',
    stay: 'leaving the server in the rescue system',
    'boot-back': 'bringing the server back to its disks',
  },
  'give-back': {
    check: 'finding out what is to be done',
    'enter-rescue': 'starting the rescue system',
    compare: 'comparing the disks with what the cluster left',
    unbootable: 'making sure that nothing starts from the disks',
    erase: 'erasing the disks',
    collect: 'reading the hardware and the disks',
    'leave-rescue': 'setting the next start to the disks',
    stay: 'leaving the server in the rescue system',
    'switch-off': 'switching the server off',
    end: 'ending the claim',
  },
};

/** The step under way in words, or its name; '' for none. */
export function stepLabel(op: Operation): string {
  return STEP_LABEL[op.action]?.[op.step] ?? op.step;
}

/** Where an operation of several steps is: "step 2 of 5: copy", "cleaning up, 1 of 2: disarm"; '' otherwise. */
export function stepText(op: Operation): string {
  if (!stepsActive(op)) return '';
  const place = op.stepIndex > 0 && op.stepCount > 0 ? `${op.stepIndex} of ${op.stepCount}` : '';
  const label = stepLabel(op);
  if (op.cleanup) return place ? `cleaning up, ${place}: ${label}` : `cleaning up: ${label}`;
  return place ? `step ${place}: ${label}` : `step ${label}`;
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
