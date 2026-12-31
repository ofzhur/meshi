// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Acquisition through the ISP's rescue system (docs/hosts.md, "Acquiring
// through the rescue system").

import type { Account, Host, HostDetail } from '../api/types';
import { heldRefusal } from './hold';
import { isClaimed } from './power';
import { rescueOf } from './rescueSetting';

/**
 * Whether the account's provider reports no host key for its rescue
 * system: the account then has to allow the first key it shows
 * (trustsFirstHostKey).
 */
export function rescueKeyUnreported(provider: string): boolean {
  return provider === 'hetzner-cloud';
}

/**
 * The label of the checkbox for acquisition.rescue.trustFirstHostKey in the
 * account's settings. The API's refusals name the checkbox too
 * (newHostKeyProblem in api/v1alpha1/acquisition.go); a test holds the two
 * together.
 */
export const FIRST_HOST_KEY_LABEL = "Trust a rescue system's first host key";

/** The label of the checkbox for inspection.passwordToNewHostKey, which says what happens to the account's password. */
export const PASSWORD_TO_NEW_HOST_KEY_LABEL = 'Send the password to a new host key';

/**
 * Whether the account lets meshi trust the first host key of a rescue system
 * that meshi started, as v1alpha1.TrustsFirstHostKey: by the setting for that
 * alone, or by the older one that lets its password go to a new host key too.
 */
export function trustsFirstHostKey(account: Pick<Account, 'acquisition' | 'inspection'>): boolean {
  return rescueOf(account).trustFirstHostKey || (account.inspection?.passwordToNewHostKey ?? false);
}

/**
 * Why meshi enters no rescue system of the account's servers: the checkbox
 * FIRST_HOST_KEY_LABEL is off where the provider reports no host key; null
 * when that is not in the way. Whoever may not write the account reads who
 * can turn it on.
 */
export function newHostKeyProblem(account: Account, canWriteAccount: boolean): string | null {
  if (!rescueKeyUnreported(account.type) || trustsFirstHostKey(account)) return null;
  return `Hetzner Cloud reports no host key for its rescue system: ${canWriteAccount ? '' : 'an admin can '}turn on "${FIRST_HOST_KEY_LABEL}" in the account's settings`;
}

/** What ?setting= of the accounts page says to open an account's dialog at that checkbox. */
export const NEW_HOST_KEY_SETTING = 'new-host-key';

/** The accounts page with the edit dialog of a host's account open, at the checkbox FIRST_HOST_KEY_LABEL. */
export function newHostKeyPath(host: Pick<HostDetail, 'namespace' | 'account'>): string {
  return `/accounts?edit=${encodeURIComponent(host.namespace)}/${encodeURIComponent(host.account)}&setting=${NEW_HOST_KEY_SETTING}`;
}

/**
 * Why a host cannot be acquired through its ISP's rescue system, as the
 * API refuses it; null when nothing is in the way. Without its account
 * (not read yet) only what the host says counts: the API has the last
 * word. A host of a list does not say what its provider can do; its account
 * does. canWriteAccount says whether the principal holds accounts.write in
 * the host's namespace.
 */
export function rescueProblem(host: Host & Partial<Pick<HostDetail, 'accountCapabilities'>>, account: Account | undefined, canWriteAccount: boolean): string | null {
  const caps = host.accountCapabilities ?? account?.capabilities ?? [];
  if (isClaimed(host)) return 'Never on a claimed host, also not with force';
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
