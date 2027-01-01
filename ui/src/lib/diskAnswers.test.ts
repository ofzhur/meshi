// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { DisksFree, HostDisks } from '../api/types';
import { hosts, looked } from '../test/fixtures';
import { mockDecision, mockPlan } from '../test/mockDisks';
import { createMockState } from '../test/mockApi';
import { answerHere, asksAboutDisks, DISK_ANSWERS, knownDisks, pastDecision, pastKeep, SEEN, wishText, withDisks, type DiskAnswer, type KnownDisks } from './diskAnswers';

const free = (reason: string): DisksFree => ({ status: 'False', reason, message: '' });

// A day names its year once another year began.
beforeEach(() => void vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-12-20T12:00:00Z') }));
afterEach(() => void vi.useRealTimers());

describe('what is known of the disks', () => {
  it.each<[string, string, KnownDisks]>([
    ['not-looked', 'NotLooked', 'unseen'],
    ['blank', 'Blank', 'blank'],
    ['old-system', 'Undecided', 'oldSystem'],
    ['has-data', 'Undecided', 'data'],
    ['cannot-tell', 'Undecided', 'unsure'],
    // a decision that holds, made with a look or without one
    ['has-data', 'Decided', 'decided'],
    ['not-looked', 'Freed', 'decided'],
    ['has-data', 'KeepsData', 'keeps'],
    // one that does not any more: somebody decides anew
    ['has-data', 'Changed', 'data'],
    ['old-system', 'RunOut', 'oldSystem'],
  ])('%s, %s', (word, reason, want) => {
    expect(knownDisks({ word: word as 'blank', free: free(reason) })).toBe(want);
  });

  it('is nothing for a host that says nothing', () => {
    expect(knownDisks(null)).toBe('unseen');
    expect(knownDisks({ word: 'blank', free: null })).toBe('blank');
  });
});

const DAY = '2026-12-17T09:00:00Z';
const host = hosts()[0]!;

/** GET …/disks of a look with data, and a decision about it that anna made. */
function judged(way: 'erase' | 'keep', condition: Partial<DisksFree>, problem = ''): HostDisks {
  const { answer } = looked('data');
  const plan = mockPlan(host, answer, SEEN);
  const decision = { ...mockDecision(plan, SEEN, 'user:anna', false, '', 'Person', Date.parse(DAY)), way: problem ? '' : way, problem };
  return { ...answer, decision: decision as HostDisks['decision'], condition: { status: 'False', reason: 'Decided', message: '', ...condition } };
}

describe('a host with what the API says of its disks now', () => {
  it('has the decision and the look that its own summary does not have yet', () => {
    const before = { ...host, disks: { ...looked('old-system').summary, way: '' as const, by: '', decidedAt: null } };
    expect(knownDisks(before.disks)).toBe('oldSystem');
    const now = withDisks(before, judged('keep', { reason: 'KeepsData' })).disks;
    expect(knownDisks(now)).toBe('keeps');
    expect(now).toMatchObject({ word: 'has-data', way: 'keep', by: 'user:anna', decidedAt: DAY, free: { reason: 'KeepsData' } });
    // also of a host that has no summary at all
    expect(knownDisks(withDisks({ ...host, disks: null }, judged('erase', { reason: 'Decided' })).disks)).toBe('decided');
  });

  it('has no decision any more that somebody took back', () => {
    const before = { ...host, disks: { ...looked('data').summary, way: 'erase' as const, by: 'user:anna', free: free('Decided') } };
    expect(knownDisks(withDisks(before, { ...looked('data').answer, condition: free('Undecided') }).disks)).toBe('data');
  });

  it('was looked at, where it says so and the API cannot read what was found', () => {
    const before = { ...host, disks: looked('data').summary };
    const now = withDisks(before, { ...looked('data').answer, survey: null, condition: free('NotLooked') }).disks;
    expect(now).toMatchObject({ word: 'has-data', sentence: before.disks.sentence, free: { reason: 'NotLooked' } });
    // so nothing is decided about it as of a server that nobody looked at
    expect(answerHere(knownDisks(now), 'anything').wish).toEqual(SEEN);
  });

  it('is as it was while nothing is read, or known', () => {
    expect(withDisks(host, undefined)).toBe(host);
    expect(withDisks({ ...host, disks: null }, { ...looked('data').answer, survey: null, decision: null }).disks).toBeNull();
  });
});

describe('a decision that does not hold any more', () => {
  const changed = { reason: 'Changed', message: 'the disks changed since anna decided: data/mail (40 GB) is new' };

  it('is told with who made it, what it was and why it does not hold', () => {
    expect(pastDecision(judged('keep', changed))).toBe(
      'anna decided on 17 Dec: keep the data, replace the system. That does not hold any more (the disks changed since anna decided: data/mail (40 GB) is new)',
    );
    expect(pastDecision(judged('erase', { reason: 'RunOut', message: 'the decision is older than 30 days' }))).toBe(
      'anna decided on 17 Dec: erase everything. That does not hold any more (the decision is older than 30 days)',
    );
    expect(pastDecision(judged('erase', { reason: 'NotLooked' }, 'it is of a later meshi'))).toBe(
      'There is a decision about its disks that cannot be read (it is of a later meshi)',
    );
  });

  it('is not one that holds, nor none', () => {
    for (const reason of ['Decided', 'Freed', 'KeepsData']) expect(pastDecision(judged('keep', { reason }))).toBe('');
    expect(pastDecision({ decision: null, condition: free('Undecided') })).toBe('');
  });

  it('is told from the summary of a host where it was to keep the data', () => {
    for (const reason of ['Changed', 'RunOut', 'NotLooked']) {
      expect(pastKeep(withDisks(host, judged('keep', { reason })).disks)).toBe('anna decided on 17 Dec: keep the data, replace the system. That does not hold any more');
      expect(pastKeep(withDisks(host, judged('erase', { reason })).disks)).toBe('');
    }
    expect(pastKeep(withDisks(host, judged('keep', { reason: 'KeepsData' })).disks)).toBe('');
    expect(pastKeep(null)).toBe('');
  });
});

describe('what an answer comes to', () => {
  const blind = (allow: string) => ({ way: 'erase', allow });
  it.each<[KnownDisks, DiskAnswer, object | null, RegExp | null]>([
    ['unseen', 'ask', null, null],
    ['unseen', 'seen', null, /^Nobody has looked/],
    ['unseen', 'oldSystem', blind('ifOldSystem'), null],
    ['unseen', 'anything', blind('anything'), null],
    ['oldSystem', 'ask', null, null],
    ['oldSystem', 'seen', SEEN, null],
    ['oldSystem', 'oldSystem', SEEN, null],
    ['oldSystem', 'anything', SEEN, /were looked at/],
    ['data', 'seen', SEEN, null],
    ['data', 'oldSystem', null, /more than an old system/],
    ['data', 'anything', SEEN, /and no more$/],
    ['unsure', 'seen', SEEN, null],
    ['unsure', 'oldSystem', null, /could not tell/],
    // nothing is decided about these, whatever the answer is
    ['blank', 'seen', null, null],
    ['blank', 'anything', null, null],
    ['decided', 'anything', null, null],
    ['keeps', 'seen', null, null],
  ])('of disks that are %s, with %s', (known, answer, wish, but) => {
    const here = answerHere(known, answer);
    expect(here.wish).toEqual(wish);
    if (but) expect(here.but).toMatch(but);
    else expect(here.but).toBe('');
  });

  it('is a wish that the API takes for such a server, whatever it is', () => {
    const [host] = createMockState().hosts;
    for (const look of ['data', 'old-system', 'mixed', null] as const) {
      const kept = look ? looked(look).answer : undefined;
      const known = knownDisks(withDisks(host!, kept).disks);
      for (const { answer } of DISK_ANSWERS) {
        const { wish } = answerHere(known, answer);
        if (wish) expect(mockPlan(host!, kept, wish), `${look}, ${answer}`).toMatchObject({ problems: [], hash: expect.stringMatching(/^[0-9a-f]{64}$/) as string });
      }
    }
  });

  it('asks only where nobody decided, and there is something', () => {
    expect((['decided', 'keeps', 'blank', 'oldSystem', 'data', 'unsure', 'unseen'] as const).filter(asksAboutDisks)).toEqual(['oldSystem', 'data', 'unsure', 'unseen']);
  });

  it('is worded as the page about the disks words a decision', () => {
    expect(wishText(SEEN)).toBe('Erase everything');
    expect(wishText({ way: 'erase', allow: 'ifOldSystem' })).toBe('Without a look, only if it is blank or has an old system and nothing else');
    expect(wishText({ way: 'erase', allow: 'anything' })).toBe('Without a look, whatever is on it may be lost');
  });
});
