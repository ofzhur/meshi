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
 * Why a host cannot be acquired through its ISP's rescue system, as the
 * API refuses it; null when nothing is in the way. Without its account
 * (not read yet) only what the host says counts: the API has the last
 * word.
 */
export function rescueProblem(host: HostDetail, account: Account | undefined): string | null {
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
  if (account && rescueKeyUnreported(account.type) && !account.inspection?.passwordToNewHostKey) {
    return "Hetzner Cloud reports no host key for its rescue system: allow the first one in the account's SSH settings";
  }
  if (!host.ipv4) return 'The server has no IPv4 address to reach its rescue system at';
  return null;
}
