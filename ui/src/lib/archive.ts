// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Archived hosts: decommissioned servers meshi keeps a record of, counted
// nowhere (docs/hosts.md).

import type { HistoryEntry, Host, HostAction, HostDetail } from '../api/types';
import { formatDate } from './format';
import { holderText } from './hold';
import { ACTION_LABEL } from './status';

/** The longest reason the API takes, in characters. */
export const MAX_ARCHIVE_REASON = 1024;

/** Whether the ISP still lists a host's server. */
export function stillListed(host: Pick<Host, 'removedAt'>): boolean {
  return host.removedAt === null;
}

/** Whether the ISP says a server is cancelled (Robot: until its term ends). */
export function cancelledAtISP(host: Pick<Host, 'providerStatus'>): boolean {
  return host.providerStatus.toLowerCase() === 'cancelled';
}

/** The UTC date of a time, as the UI shows dates. */
export const dateOf = (time: string | null) => formatDate(time ? time.slice(0, 10) : null);

/**
 * Where an archived host's server is: gone from the listing, or still
 * listed (and cancelled). A deleted account lists nothing any more: what
 * its last listing said is all that is known.
 */
export function listingState(host: Pick<Host, 'removedAt' | 'providerStatus' | 'lastSeen'>, accountExists = true): string {
  if (!stillListed(host)) return 'removed';
  if (!accountExists) return `account deleted; last listed ${dateOf(host.lastSeen)}`;
  return cancelledAtISP(host) ? 'still listed (cancelled)' : 'still listed';
}

/** Why an archived host cannot be restored now; undefined when it can. */
export function restoreBlocked(accountExists: boolean): string | undefined {
  return accountExists ? undefined : 'Its account was deleted: add the account again to restore the host';
}

/**
 * Whether a host's history does not tell yet that it was archived or
 * restored: the API writes the archive, the host controller the history
 * entry a moment later.
 */
export function historyBehind(h: Pick<HostDetail, 'archive' | 'history'>): boolean {
  const marks = h.history.filter((e) => e.type === 'Archived' || e.type === 'Restored');
  if (h.archive) {
    const at = Date.parse(h.archive.archivedAt ?? '');
    return !marks.some((e) => e.type === 'Archived' && Date.parse(e.time ?? '') === at);
  }
  return marks.at(-1)?.type === 'Archived';
}

/** What a history entry says: a line, an optional second one, and whether it tells of a failure. */
export function describeEntry(e: HistoryEntry): { text: string; detail: string; failed: boolean } {
  switch (e.type) {
    case 'Discovered':
      return { text: 'Discovered: the listing first had the server', detail: '', failed: false };
    case 'Phase':
      return { text: `Phase ${e.phase}`, detail: '', failed: false };
    case 'Missing':
      return { text: 'Missing: the listing no longer had the server', detail: '', failed: false };
    case 'Listed':
      return { text: `Listed again${e.phase ? `; phase ${e.phase}` : ''}`, detail: '', failed: false };
    case 'Operation': {
      const action = ACTION_LABEL[e.action as HostAction] ?? e.action;
      const state = e.state === 'Succeeded' ? 'succeeded' : e.state === 'Failed' ? 'failed' : e.state;
      return { text: `${action} ${state}${e.by ? `, asked by ${e.by}` : ''}`, detail: e.message, failed: e.state === 'Failed' };
    }
    case 'Archived':
      return { text: `Archived${e.by ? ` by ${e.by}` : ''}`, detail: e.message, failed: false };
    case 'Restored':
      return { text: `Restored${e.phase ? `; phase ${e.phase}` : ''}`, detail: '', failed: false };
    case 'Installed':
      // The message names the system, the host name, the profile and the host key.
      return { text: `Installed${e.by ? `, asked by ${e.by}` : ''}`, detail: e.message, failed: false };
    // The message says how; where nobody asked for it, by is empty.
    case 'InRescue':
      return { text: `In the rescue system${e.by ? `, asked by ${e.by}` : ''}`, detail: e.message, failed: false };
    case 'LeftRescue':
      return { text: `Left the rescue system${e.by ? `, asked by ${e.by}` : ''}`, detail: e.message, failed: false };
    // The message says what the decision allows, and what is lost by it.
    case 'DisksDecided':
      return {
        text: e.by === 'meshi' ? "Decided about its disks, by the account's rule for new servers: it may be erased" : `Decided about its disks${e.by ? ` by ${holderText(e.by)}` : ''}`,
        detail: e.message,
        failed: false,
      };
    case 'DisksDecisionRemoved':
      return { text: 'The decision about its disks was taken back', detail: e.message, failed: false };
    // The message says that meshi moves it by itself, or why it does not.
    case 'NewServer':
      return { text: 'New server', detail: e.message, failed: false };
    // The message says as whom; when it ended is in the audit log.
    case 'Terminal':
      return { text: `Terminal opened${e.by ? ` by ${e.by}` : ''}`, detail: e.message, failed: false };
  }
  // A type of a later meshi.
  return { text: e.type, detail: e.message, failed: false };
}
