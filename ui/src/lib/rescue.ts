// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Acquisition through the ISP's rescue system (docs/hosts.md, "Acquiring
// through the rescue system").

import type { Account, HostDetail } from '../api/types';
import { heldRefusal } from './hold';

/**
 * Whether the account's provider reports no host key for its rescue
 * system: the account then has to allow the first key it shows
 * (passwordToNewHostKey), also when it has no password.
 */
export function rescueKeyUnreported(provider: string): boolean {
  return provider === 'hetzner-cloud';
}

/**
 * The label of the checkbox for passwordToNewHostKey in the account's SSH
 * settings: with a password it says what happens to that. The API's
 * refusals name the checkbox too (newHostKeyProblem in
 * api/v1alpha1/acquisition.go); a test holds the two together.
 */
export function newHostKeyLabel(hasPassword: boolean): string {
  return hasPassword ? 'Send the password to a new host key' : "Trust a rescue system's first host key";
}

/**
 * Why meshi enters no rescue system with the account's SSH settings: the
 * checkbox newHostKeyLabel names is off where the provider reports no host
 * key; null when that is not in the way. Whoever may not write the account
 * reads who can turn it on.
 */
export function newHostKeyProblem(account: Account, canWriteAccount: boolean): string | null {
  if (!rescueKeyUnreported(account.type) || account.inspection?.passwordToNewHostKey) return null;
  const label = newHostKeyLabel(account.inspection?.passwordSet ?? false);
  return `Hetzner Cloud reports no host key for its rescue system: ${canWriteAccount ? '' : 'an admin can '}turn on "${label}" in the account's SSH settings`;
}

/** What ?setting= of the accounts page says to open an account's dialog at that checkbox. */
export const NEW_HOST_KEY_SETTING = 'new-host-key';

/** The accounts page with the edit dialog of a host's account open, at the checkbox newHostKeyLabel names. */
export function newHostKeyPath(host: Pick<HostDetail, 'namespace' | 'account'>): string {
  return `/accounts?edit=${encodeURIComponent(host.namespace)}/${encodeURIComponent(host.account)}&setting=${NEW_HOST_KEY_SETTING}`;
}

/**
 * Why a host cannot be acquired through its ISP's rescue system, as the
 * API refuses it; null when nothing is in the way. Without its account
 * (not read yet) only what the host says counts: the API has the last
 * word. canWriteAccount says whether the principal holds accounts.write in
 * the host's namespace.
 */
export function rescueProblem(host: HostDetail, account: Account | undefined, canWriteAccount: boolean): string | null {
  const caps = host.accountCapabilities;
  if (host.phase === 'Claimed') return 'Never on a claimed host, also not with force';
  // held after an install it can be: meshi knows what runs on it
  if (host.hold && host.hold.reason !== 'Install') return heldRefusal(host) ?? null;
  if (host.phase === 'Missing') return 'The account does not list the server';
  if (caps.length > 0 && !(caps.includes('rescue') && caps.includes('power'))) {
    return "The account's provider has no rescue system meshi can start";
  }
  if (account && !account.inspection?.sshKeySecret) {
    return 'The account has no SSH key, and a rescue system lets meshi in with that only';
  }
  const newHostKey = account && newHostKeyProblem(account, canWriteAccount);
  if (newHostKey) return newHostKey;
  if (!host.ipv4) return 'The server has no IPv4 address to reach its rescue system at';
  return null;
}
