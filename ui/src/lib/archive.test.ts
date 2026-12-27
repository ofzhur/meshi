// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { historyEntry } from '../test/fixtures';
import { cancelledAtISP, dateOf, describeEntry, historyBehind, listingState, restoreBlocked, stillListed } from './archive';

describe('listingState', () => {
  it('says whether the ISP still lists a server, and whether it is cancelled', () => {
    const lastSeen = '2026-12-12T09:58:00Z';
    expect(listingState({ removedAt: '2026-12-01T09:00:00Z', providerStatus: 'cancelled', lastSeen })).toBe('removed');
    expect(listingState({ removedAt: null, providerStatus: 'cancelled', lastSeen })).toBe('still listed (cancelled)');
    expect(listingState({ removedAt: null, providerStatus: 'Cancelled', lastSeen })).toBe('still listed (cancelled)');
    expect(listingState({ removedAt: null, providerStatus: 'ready', lastSeen })).toBe('still listed');
    expect(stillListed({ removedAt: null })).toBe(true);
    expect(cancelledAtISP({ providerStatus: 'running' })).toBe(false);
  });

  it('says only when a deleted account last listed the server', () => {
    const host = { removedAt: null, providerStatus: 'cancelled', lastSeen: '2026-12-12T09:58:00Z' };
    expect(listingState(host, false)).toBe(`account deleted; last listed ${dateOf('2026-12-12T09:58:00Z')}`);
    expect(listingState(host, false)).toMatch(/2026/);
    expect(listingState({ ...host, removedAt: '2026-12-01T09:00:00Z' }, false)).toBe('removed');
  });
});

describe('restoreBlocked', () => {
  it('blocks the restore of a host whose account is gone', () => {
    expect(restoreBlocked(true)).toBeUndefined();
    expect(restoreBlocked(false)).toMatch(/account was deleted/);
  });
});

describe('describeEntry', () => {
  it('says what each kind of entry tells', () => {
    const at = '2026-12-01T09:00:00Z';
    expect(describeEntry(historyEntry({ time: at, type: 'Discovered' })).text).toMatch(/^Discovered/);
    expect(describeEntry(historyEntry({ time: at, type: 'Phase', phase: 'Maintenance' })).text).toBe('Phase Maintenance');
    expect(describeEntry(historyEntry({ time: at, type: 'Missing' })).text).toMatch(/^Missing/);
    expect(describeEntry(historyEntry({ time: at, type: 'Listed', phase: 'Archived' })).text).toBe('Listed again; phase Archived');
    expect(describeEntry(historyEntry({ time: at, type: 'Restored', phase: 'Available' })).text).toBe('Restored; phase Available');
    expect(describeEntry(historyEntry({ time: at, type: 'Archived', by: 'user:alice', message: 'returned' }))).toEqual({
      text: 'Archived by user:alice',
      detail: 'returned',
      failed: false,
    });
    expect(
      describeEntry(historyEntry({ time: at, type: 'Operation', action: 'reboot', state: 'Failed', by: 'token:admin', message: 'timed out' })),
    ).toEqual({ text: 'Reboot failed, asked by token:admin', detail: 'timed out', failed: true });
    expect(describeEntry(historyEntry({ time: at, type: 'Operation', action: 'power-on', state: 'Succeeded' })).text).toBe(
      'Power on succeeded',
    );
    expect(
      describeEntry(historyEntry({ time: at, type: 'Installed', by: 'user:anna', message: 'Debian 13 as web-01.example.com, profile published/debian-13' })),
    ).toEqual({ text: 'Installed, asked by user:anna', detail: 'Debian 13 as web-01.example.com, profile published/debian-13', failed: false });
  });

  it('says that a server came to wait in the rescue system, and how it left', () => {
    const at = '2026-12-01T09:00:00Z';
    expect(describeEntry(historyEntry({ time: at, type: 'InRescue', by: 'user:anna', message: 'ready in the rescue system' }))).toEqual({
      text: 'In the rescue system, asked by user:anna',
      detail: 'ready in the rescue system',
      failed: false,
    });
    expect(describeEntry(historyEntry({ time: at, type: 'LeftRescue', message: 'it restarted: its own system runs again' }))).toEqual({
      text: 'Left the rescue system',
      detail: 'it restarted: its own system runs again',
      failed: false,
    });
  });

  it('says who opened a terminal', () => {
    expect(describeEntry(historyEntry({ time: '2026-12-01T09:00:00Z', type: 'Terminal', by: 'user:alice', message: 'as root' }))).toEqual({
      text: 'Terminal opened by user:alice',
      detail: 'as root',
      failed: false,
    });
  });

  it("shows an entry of a later meshi's kind by its type", () => {
    expect(describeEntry(historyEntry({ time: '2026-12-01T09:00:00Z', type: 'Moved', message: 'to another account' }))).toEqual({
      text: 'Moved',
      detail: 'to another account',
      failed: false,
    });
  });
});

describe('historyBehind', () => {
  const archive = {
    reason: '',
    archivedBy: 'token:admin',
    archivedAt: '2026-12-10T08:00:00Z',
    price: null,
    since: null,
    sinceSource: 'firstSeen' as const,
  };
  const discovered = historyEntry({ time: '2026-12-01T09:00:00Z', type: 'Discovered' });

  it('waits for the Archived entry of this archive', () => {
    expect(historyBehind({ archive, history: [discovered] })).toBe(true);
    // An entry of an earlier archive is not this one's.
    expect(historyBehind({ archive, history: [discovered, historyEntry({ time: '2026-12-05T08:00:00Z', type: 'Archived' })] })).toBe(true);
    expect(historyBehind({ archive, history: [discovered, historyEntry({ time: '2026-12-10T08:00:00.000Z', type: 'Archived' })] })).toBe(false);
  });

  it('waits for the Restored entry after an Archived one', () => {
    const archived = historyEntry({ time: '2026-12-10T08:00:00Z', type: 'Archived' });
    expect(historyBehind({ archive: null, history: [discovered] })).toBe(false);
    expect(historyBehind({ archive: null, history: [discovered, archived, historyEntry({ time: '2026-12-11T08:00:00Z', type: 'Missing' })] })).toBe(true);
    expect(historyBehind({ archive: null, history: [discovered, archived, historyEntry({ time: '2026-12-12T08:00:00Z', type: 'Restored' })] })).toBe(false);
  });
});
