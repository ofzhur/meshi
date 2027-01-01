// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { hold, hosts, looked, rescue } from '../test/fixtures';
import { afterRelease, checkHoldNote, heldRefusal, heldText, holdDay, holderText, holdLine, releasedHold } from './hold';

const NOW = Date.parse('2026-12-20T09:00:00Z');
const named = { name: 'robot-main-2345678', serverName: 'ax41-05' };

describe('the sentences about a hold', () => {
  it('names who holds a host', () => {
    expect(holderText('user:bob')).toBe('bob');
    expect(holderText('token:admin')).toBe('token:admin');
    expect(holderText('')).toBe('someone');
  });

  it('gives the UTC day, with the year when it is another one', () => {
    expect(holdDay('2026-12-17T10:00:00Z', NOW)).toBe('17 Dec');
    expect(holdDay('2026-12-17T23:30:00-01:00', NOW)).toBe('18 Dec');
    expect(holdDay('2025-03-01T00:00:00Z', NOW)).toBe('1 Mar 2025');
    expect(holdDay(null, NOW)).toBe('');
    expect(holdDay('soon', NOW)).toBe('');
  });

  it('says who holds a host, since when and why, whatever the reason', () => {
    expect(heldText({ ...named, hold: hold() }, NOW)).toBe('bob left ax41-05 alone on 17 Dec: it is in use');
    expect(heldText({ ...named, serverName: '', hold: hold({ by: '', at: null }) }, NOW)).toBe(
      'someone left robot-main-2345678 alone: it is in use',
    );
    expect(heldText({ ...named, hold: hold({ reason: 'Install' }) }, NOW)).toBe('ax41-05 is held after an install by bob');
    expect(heldText({ ...named, hold: hold({ reason: 'GivenBack', note: 'not erased: may hold the secrets of default/md-0-abc' }) }, NOW)).toBe(
      'ax41-05 was given back on 17 Dec, and is held: not erased: may hold the secrets of default/md-0-abc',
    );
    expect(heldText({ ...named, hold: hold({ reason: 'Later' }) }, NOW)).toBe('ax41-05 is held by bob since 17 Dec (Later)');
    expect(heldText({ ...named, hold: null }, NOW)).toBe('');
  });

  it('says what helps where a held host is refused', () => {
    expect(heldRefusal({ ...named, hold: hold() }, NOW)).toBe('bob left ax41-05 alone on 17 Dec: it is in use. Release it first');
    expect(heldRefusal({ ...named, hold: hold({ reason: 'Install' }) }, NOW)).toBe('ax41-05 is held after an install by bob; release it first');
    expect(heldRefusal({ ...named, hold: null }, NOW)).toBeUndefined();
  });

  it('has a short line for the badge', () => {
    expect(holdLine(hold(), NOW)).toBe('bob, 17 Dec: it is in use');
    expect(holdLine(hold({ by: '', at: null }), NOW)).toBe('someone: it is in use');
    expect(holdLine(hold({ reason: 'Install' }), NOW)).toBe('bob, 17 Dec: held after an install');
    expect(holdLine(hold({ reason: 'GivenBack' }), NOW)).toBe('bob, 17 Dec: given back by a cluster');
    expect(holdLine(hold({ reason: 'Later' }), NOW)).toBe('bob, 17 Dec: Later');
  });

  it('says which hold a release ends', () => {
    expect(releasedHold(hold(), NOW)).toBe('bob left this server alone on 17 Dec: "runs the old shop"');
    expect(releasedHold(hold({ note: '' }), NOW)).toBe('bob left this server alone on 17 Dec: it is in use');
    expect(releasedHold(hold({ reason: 'Install', note: '' }), NOW)).toBe('This server is held after an install by bob');
    expect(releasedHold(hold({ reason: 'GivenBack', note: 'not erased' }), NOW)).toBe('A cluster gave this server back on 17 Dec: "not erased"');
    expect(releasedHold(hold({ reason: 'Later', at: null }), NOW)).toBe('This server is held by bob (Later): "runs the old shop"');
  });
});

describe('the phase after a release', () => {
  const host = {
    phase: 'Held' as const,
    removedAt: null,
    maintenance: false,
    detailsUpdated: '2026-12-12T09:00:00Z',
    acquisition: { state: 'acquired' as const, message: '', arrival: '' as const },
  };

  it('is the one the host has without its hold', () => {
    expect(afterRelease(host)).toEqual({ phase: 'Available', why: '' });
    expect(afterRelease({ ...host, maintenance: true, detailsUpdated: null }).phase).toBe('Maintenance');
    expect(afterRelease({ ...host, detailsUpdated: null })).toEqual({ phase: 'Pending', why: 'its details were not read yet' });
    expect(afterRelease({ ...host, acquisition: { state: 'waiting', message: '', arrival: '' } })).toEqual({ phase: 'Pending', why: 'waiting for acquisition' });
    const before = { ...host, acquisition: { state: 'waiting' as const, message: '', arrival: 'Before' as const } };
    expect(afterRelease(before)).toEqual({ phase: 'Pending', why: 'look at it first' });
    expect(afterRelease({ ...before, hardware: { ...hosts()[0]!.hardware!, source: 'ssh' } })).toEqual({
      phase: 'Pending',
      why: 'looked at: take it or leave it alone',
    });
    // That its server waits in the rescue system keeps no host Pending.
    for (const state of ['Ready', 'NoAnswer']) {
      const waiting = { ...hosts()[0]!, rescue: rescue({ state }) };
      expect(afterRelease(waiting)).toEqual({ phase: 'Available', why: '' });
    }
    expect(afterRelease({ ...host, phase: 'Missing', maintenance: true }).phase).toBe('Missing');
    expect(afterRelease({ ...host, removedAt: '2026-12-18T09:00:00Z' }).phase).toBe('Missing');
  });

  it('is Available in an account that requires the rescue system only where the server waits there, its disks free', () => {
    const wants = { conditions: [{ type: 'InRescue', status: 'False' as const, reason: 'NotThere', message: '', lastTransitionTime: null }] };
    const empty = { ...host, ...wants, disks: looked('empty').summary };
    expect(afterRelease({ ...empty, rescue: rescue() })).toEqual({ phase: 'Available', why: '' });
    expect(afterRelease({ ...empty, rescue: rescue({ state: 'NotThere' }) })).toEqual({ phase: 'Pending', why: 'its server does not wait in the rescue system' });
    expect(afterRelease(empty).why).toBe('its server does not wait in the rescue system');
    expect(afterRelease({ ...empty, rescue: rescue({ state: 'Moving' }) }).why).toBe('its server is on its way to the rescue system');
    expect(afterRelease({ ...empty, rescue: rescue({ state: 'NoAnswer' }) }).why).toBe('its server does not answer in the rescue system');
    // The release takes a decision back, unless it frees the disks.
    const data = { ...empty, disks: looked('data').summary, rescue: rescue() };
    expect(afterRelease(data)).toEqual({ phase: 'Pending', why: 'somebody is to decide what happens to its disks' });
    expect(afterRelease(data, true)).toEqual({ phase: 'Available', why: '' });
    // Nobody looked at them, and freeing says nothing of where the server is.
    expect(afterRelease({ ...empty, disks: null, rescue: rescue() }).phase).toBe('Pending');
    expect(afterRelease({ ...data, rescue: rescue({ state: 'NotThere' }) }, true).phase).toBe('Pending');
    // The rule of the other accounts asks for none of that.
    expect(afterRelease({ ...data, conditions: [], rescue: null })).toEqual({ phase: 'Available', why: '' });
  });
});

describe('the note of a hold', () => {
  it('may be left out, and is short text of one line', () => {
    expect(checkHoldNote('')).toBeNull();
    expect(checkHoldNote('  runs the old shop ')).toBeNull();
    expect(checkHoldNote('ä'.repeat(128))).toBeNull();
    expect(checkHoldNote('ä'.repeat(129))).toBe('is longer than 256 bytes');
    expect(checkHoldNote('the old\tshop')).toBe('must be text without control characters');
  });
});
