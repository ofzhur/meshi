// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { Tone } from '../components/ui/tones';
import type { Account, HostAction, HostPhase, OperationState, PowerState } from '../api/types';

export const PHASE_TONE: Record<HostPhase, Tone> = {
  Pending: 'info',
  Available: 'success',
  Maintenance: 'warning',
  Claimed: 'violet',
  Missing: 'danger',
};

export const PHASE_HELP: Record<HostPhase, string> = {
  Pending: 'Listed; its details were not read yet',
  Available: 'Ready to be claimed by a cluster',
  Maintenance: 'Held back by an operator',
  Claimed: 'In use by a Cluster API machine',
  Missing: "The account's last listing did not have it",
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
  'power-on': 'Power on',
  'power-off': 'Power off',
  'power-off-hard': 'Power off (hard)',
  reboot: 'Reboot',
  reset: 'Reset',
};

/** What an action does, for confirmations. */
export const ACTION_HELP: Record<HostAction, string> = {
  refresh: "Reads the provider's details and hardware of the host again.",
  inspect: 'Logs in over SSH and reads the hardware with read-only commands.',
  'power-on': 'Switches the server on.',
  'power-off': 'Asks the operating system to shut down (ACPI).',
  'power-off-hard': 'Cuts the power at once, as pulling the plug. Unsaved data is lost.',
  reboot: 'Asks the operating system to restart (ACPI).',
  reset: 'Resets the server at once, as pressing the reset button. Unsaved data is lost.',
};

export function isOperationActive(state: OperationState | undefined): boolean {
  return state === 'Pending' || state === 'Running';
}

export interface ProviderMeta {
  label: string;
  short: string;
  kind: 'bare-metal' | 'cloud' | 'other';
}

const PROVIDERS: Record<string, ProviderMeta> = {
  'hetzner-robot': { label: 'Hetzner Robot', short: 'Robot', kind: 'bare-metal' },
  'hetzner-cloud': { label: 'Hetzner Cloud', short: 'Cloud', kind: 'cloud' },
};

export function providerMeta(type: string): ProviderMeta {
  return PROVIDERS[type] ?? { label: type || 'unknown', short: type || 'unknown', kind: 'other' };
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
