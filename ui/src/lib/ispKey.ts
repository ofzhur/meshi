// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// An account's SSH key at its ISP (docs/accounts.md, "The key at the
// ISP"): what the card and the dialogs write for it.

import type { Account } from '../api/types';
import { dateOf } from './archive';

/**
 * A key's name at the ISP as the UI writes it. The names meshi gives end
 * with the first 8 digits of the key's MD5 fingerprint. Two keys can have
 * any other name at Hetzner Robot, so the fingerprint stands beside it, by
 * which Robot's key management tells them apart.
 */
export function ispKeyName(name: string, fingerprintMD5: string): string {
  const digits = fingerprintMD5.replaceAll(':', '').slice(0, 8);
  return !digits || name.endsWith(digits) ? name : `${name} (MD5 ${fingerprintMD5})`;
}

/** Whether a sync can add a key only with credentials that may write: a Hetzner Cloud token can have Read permission alone. */
export function keyNeedsWriteToken(provider: string): boolean {
  return provider === 'hetzner-cloud';
}

/**
 * The key an account has now, as the ISP is known to have it: as the last
 * sync found it, else as meshi registered it (on: that day; "" when a sync
 * found it, or the day is unknown). Null when meshi knows of none.
 */
export function presentKeyAtISP(account: Pick<Account, 'ssh' | 'keysAtISP'>): { text: string; on: string } | null {
  const ssh = account.ssh;
  if (!ssh?.fingerprintMD5) return null;
  if (ssh.atISP?.name) return { text: ispKeyName(ssh.atISP.name, ssh.fingerprintMD5), on: '' };
  const entry = account.keysAtISP.find((k) => k.fingerprintMD5 === ssh.fingerprintMD5);
  if (!entry) return null;
  return { text: ispKeyName(entry.name, entry.fingerprintMD5), on: entry.registeredAt ? dateOf(entry.registeredAt) : '' };
}
