// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { Host, HostRescue, Operation } from '../api/types';
import { looked, ONE_STEP, rescue } from '../test/fixtures';
import { afterRestart, endsReturn, isReturn, movesBack, returnDecided, returnOfToday, returnText, returnUndecided, returnWaits, selectionEndsReturns, takesReturn } from './returns';

const REQUIRED = [{ type: 'InRescue' }] as Host['conditions'];
const NOW = Date.parse('2026-12-12T03:20:00Z');
const op = (o: Partial<Operation> = {}): Operation => ({
  ...ONE_STEP, id: '7q2t9k3x1m5a8', action: 'acquire-rescue', state: 'Pending', message: '', requestedBy: 'meshi', reason: 'restarted',
  requestedAt: '2026-12-12T03:10:00Z', startedAt: null, finishedAt: null, ...o,
});
/** A host whose server was there before, or that says nothing of it; and a new one. */
const THERE: Host['acquisition'] = { state: 'acquired', message: '', arrival: '', arrivalMessage: '' };
const NEW: Host['acquisition'] = { ...THERE, arrival: 'New' };
const host = (o: Partial<Operation> | null, r: Partial<HostRescue> = {}): Pick<Host, 'rescue' | 'lastOperation'> => ({
  lastOperation: o && op(o),
  rescue: rescue({ state: 'Moving', by: 'meshi', ...r }),
});

describe('a server that waits', () => {
  it('is moved back after a restart where its account wants it there, and nobody took it', () => {
    const own = 'After a restart it starts from its disks.';
    const waits = { acquisition: THERE, disks: null, conditions: REQUIRED, phase: 'Available' as const, rescue: rescue({ ownSystemKnown: true }) };
    const back = `${own} Where nobody asked meshi for that restart, meshi moves it back, at most 3 times a day`;
    expect(afterRestart(waits, { paused: false }, NOW)).toBe(`${back}.`);
    expect(afterRestart({ ...waits, phase: 'Held' }, undefined, NOW)).toBe(own);
    expect(afterRestart({ ...waits, conditions: [] }, undefined, NOW)).toBe(own);
    // A new one has to prove again that nobody has used it: meshi leaves any other to a person.
    const proved = `${own} Where nobody asked meshi for that restart, and its log proves that nobody has logged in since, meshi moves it back, at most 3 times a day`;
    expect(afterRestart({ ...waits, acquisition: NEW }, undefined, NOW)).toBe(`${proved}.`);
    expect(afterRestart({ ...waits, acquisition: NEW }, { paused: true }, NOW)).toMatch(/does not move it back while its account is paused\.$/);
    // An older meshi does not say whether it knows the server's own system.
    expect(afterRestart({ ...waits, rescue: rescue() }, undefined, NOW)).toBe(`${back}.`);
  });

  it('is not moved back in the words where meshi would not do it', () => {
    const own = 'After a restart it starts from its disks';
    const waits = (r: Partial<HostRescue>) => ({ acquisition: THERE, disks: null, conditions: REQUIRED, phase: 'Available' as const, rescue: rescue({ ownSystemKnown: true, ...r }) });
    expect(afterRestart(waits({}), { paused: true }, NOW)).toBe(`${own}, and meshi does not move it back while its account is paused.`);
    expect(afterRestart(waits({ ownSystemKnown: false }), undefined, NOW)).toBe(
      `${own}, and meshi does not move it back: it did not see the host keys of that system as it shut the server down.`,
    );
    const at = ['2026-12-11T03:19:00Z', '2026-12-12T01:00:00Z', '2026-12-12T02:00:00Z'];
    expect(afterRestart(waits({ returns: at }), undefined, NOW)).toMatch(/moves it back, at most 3 times a day \(2 so far\)\.$/);
    expect(afterRestart(waits({ returns: [at[1]!, at[2]!, '2026-12-12T03:00:00Z'] }), undefined, NOW)).toBe(
      `${own}. meshi moved it back 3 times within 24 hours: the next time you decide.`,
    );
    const disks = (way: string, reason: string) => ({ ...looked('data').summary, way, free: { status: 'False' as const, reason, message: '' } });
    const kept = `${own}, and meshi does not move it back: its data is to be kept.`;
    expect(afterRestart({ ...waits({}), phase: 'Pending', disks: disks('keep', 'KeepsData') }, undefined, NOW)).toBe(kept);
    // Also where that decision ran out.
    expect(afterRestart({ ...waits({}), phase: 'Pending', disks: disks('keep', 'RunOut') }, undefined, NOW)).toBe(kept);
    expect(afterRestart({ ...waits({}), disks: disks('erase', 'Decided') }, undefined, NOW)).toMatch(/meshi moves it back, at most 3 times a day\.$/);
  });
});

describe('a server that meshi moves back by itself', () => {
  it('is one whose move nobody else asked for', () => {
    expect(isReturn(op())).toBe(true);
    expect(isReturn(op({ requestedBy: 'user:meshi' }))).toBe(false);
    expect(isReturn(op({ action: 'acquire' }))).toBe(false);
    expect(isReturn(null)).toBe(false);
    expect([returnWaits(host({})), returnWaits(host({ state: 'Running' })), returnWaits(host({ requestedBy: 'user:anna' }))]).toEqual([true, false, false]);
    expect([movesBack(host({})), movesBack(host({ state: 'Running' })), movesBack(host({ requestedBy: 'user:anna' }))]).toEqual([true, true, false]);
    expect(movesBack(host({ state: 'Failed' }, { state: 'NotThere' }))).toBe(false);
  });

  it('is counted over 24 hours, with the move that waits', () => {
    const returns = ['2026-12-11T03:19:00Z', '2026-12-11T03:21:00Z', '2026-12-12T01:00:00Z'];
    expect(returnOfToday(host({}, { returns }), NOW)).toBe(3);
    expect(returnOfToday(host({ state: 'Running' }, { returns }), NOW)).toBe(2);
    expect(returnOfToday(host({}), NOW)).toBe(1);
  });

  it('is told with its place, or as one that is moved now', () => {
    expect(returnText(host({}, { before: 2 }), NOW)).toBe('meshi moves it back: 2 moves are before it (1 of 3 today)');
    expect(returnText(host({}, { before: 0 }), NOW)).toBe('meshi moves it back: it is next (1 of 3 today)');
    expect(returnText(host({}), NOW)).toBe('meshi moves it back (1 of 3 today)');
    expect(returnText(host({ state: 'Running' }, { returns: ['2026-12-12T03:12:00Z'] }), NOW)).toBe('meshi moves it back now (1 of 3 today)');
  });
});

describe('what meshi decides about such a server', () => {
  const said = (message: string, r: Partial<HostRescue> = {}) => ({ rescue: rescue({ state: 'NotThere', message, by: '', ...r }) });

  it('is open where the API says so, and decided once the host says why', () => {
    const runs = 'it restarted: its own system runs again';
    expect([returnUndecided(said(runs, { undecided: true })), returnUndecided(said(runs)), returnUndecided({ rescue: null })]).toEqual([true, false, false]);
    expect(returnDecided(said(`${runs}; meshi does not move it back: its host was in maintenance`))).toBe(true);
    expect(returnDecided(said(`${runs}; somebody cancelled the move back that meshi had asked for`))).toBe(true);
    expect([returnDecided(said(runs)), returnDecided(said('anna asked to reboot it')), returnDecided({ rescue: null })]).toEqual([false, false, false]);
  });

  it('ends with a power action, or a hold, and says so before', () => {
    const waiting = { ...host({}), conditions: REQUIRED, phase: 'Pending' as const, power: 'on' as const };
    const place = 'This takes the place of the move that waits, and meshi does not move the server back by itself then.';
    expect(['power-on', 'power-off', 'reboot', 'reset', 'hold'].map((a) => endsReturn(waiting, a as 'reset'))).toEqual(Array(5).fill(place));
    expect(['inspect', 'acquire-rescue', 'install'].map((a) => endsReturn(waiting, a as 'inspect'))).toEqual(['', '', '']);

    const ready = { lastOperation: null, rescue: rescue(), conditions: REQUIRED, phase: 'Available' as const, power: 'on' as const };
    expect(endsReturn(ready, 'reboot')).toBe('meshi does not move it back by itself then, as somebody asked for this.');
    expect(endsReturn(ready, 'hold')).toBe('');
    expect(endsReturn({ ...ready, conditions: [] }, 'reboot')).toBe('');
    expect(endsReturn({ ...ready, rescue: rescue({ state: 'NotThere' }) }, 'reboot')).toBe('');
    expect(endsReturn({ ...waiting, ...host({ state: 'Running' }) }, 'reboot')).toBe('');
    // Power on does nothing to a server that is ready there, and on: meshi still moves it back after its next restart.
    expect(endsReturn(ready, 'power-on')).toBe('');
    expect(endsReturn({ ...ready, power: 'off' }, 'power-on')).toBe('meshi does not move it back by itself then, as somebody asked for this.');
    expect(endsReturn({ ...ready, rescue: rescue({ state: 'NoAnswer' }) }, 'power-on')).not.toBe('');
  });

  it('ends with them also before meshi has decided anything', () => {
    const undecided = { ...said('it restarted: its own system runs again', { undecided: true }), lastOperation: null, conditions: REQUIRED, phase: 'Pending' as const, power: 'on' as const };
    const then = 'meshi does not move it back by itself then.';
    expect(['power-on', 'power-off', 'reboot', 'reset', 'hold'].map((a) => endsReturn(undecided, a as 'reset'))).toEqual(Array(5).fill(then));
    expect(endsReturn(undecided, 'inspect')).toBe('');
    expect(endsReturn({ ...undecided, ...said('it restarted: its own system runs again') }, 'hold')).toBe('');
  });

  it('ends with a move of somebody, or an install, and says so before', () => {
    const restarted = 'It restarted while it waited in the rescue system.';
    const waiting = host({});
    expect(takesReturn(waiting, 'wait')).toBe(`${restarted} This takes the place of the move back that meshi asked for by itself.`);
    expect(takesReturn(waiting, 'back')).toBe(`${restarted} This takes the place of the move back that meshi asked for by itself, and meshi does not move it back then.`);
    expect(takesReturn(waiting, 'install')).toBe(`${restarted} The install takes the place of the move back that meshi asked for by itself, and meshi does not move it back then.`);
    const undecided = { ...said('it restarted: its own system runs again', { undecided: true }), lastOperation: null };
    const asked = ['wait', 'back', 'install'] as const;
    expect(asked.map((a) => takesReturn(undecided, a))).toEqual(['', `${restarted} meshi does not move it back by itself then.`, `${restarted} meshi does not move it back by itself then.`]);
    expect(asked.map((a) => takesReturn({ rescue: rescue(), lastOperation: null }, a))).toEqual(['', '', '']);
    expect(asked.map((a) => takesReturn(host({ requestedBy: 'user:anna' }), a))).toEqual(['', '', '']);
  });
});

describe('a selection of hosts', () => {
  const none = { conditions: REQUIRED, phase: 'Pending' as const, rescue: null, lastOperation: null, power: 'on' as const };
  const back = { ...none, ...host({}) };
  const runs = { ...none, ...host({ state: 'Running' }) };
  const theirs = { ...none, ...host({ requestedBy: 'user:anna' }) };
  const ready = { ...none, phase: 'Available' as const, rescue: rescue() };

  it('says how many of its servers meshi does not move back by itself then', () => {
    expect(selectionEndsReturns([none, runs, theirs], 'reboot')).toBe('');
    expect(selectionEndsReturns([back], 'reboot')).toBe('meshi does not move it back to the rescue system by itself then.');
    expect(selectionEndsReturns([back, ready], 'power-off')).toBe('meshi does not move them back to the rescue system by itself then.');
    // The one that is ready there and on is left as it is.
    expect(selectionEndsReturns([back, ready, theirs], 'power-on')).toBe('meshi does not move 1 of them back to the rescue system by itself then.');
    expect(selectionEndsReturns([back, { ...ready, power: 'off' }, theirs], 'power-on')).toBe('meshi does not move 2 of them back to the rescue system by itself then.');
    const undecided = { ...none, rescue: rescue({ state: 'NotThere', undecided: true }) };
    expect(selectionEndsReturns([undecided, theirs], 'reboot')).toBe('meshi does not move 1 of them back to the rescue system by itself then.');
    // Who leaves a server alone that waits takes no move back with that: its host is not free.
    expect(selectionEndsReturns([back, ready, theirs], 'hold')).toBe('meshi does not move 1 of them back to the rescue system by itself then.');
    expect(selectionEndsReturns([back], 'refresh')).toBe('');
  });

  it('says it of the moves that somebody withdraws', () => {
    expect(selectionEndsReturns([theirs], 'withdraw')).toBe('');
    expect(selectionEndsReturns([back], 'withdraw')).toBe(
      'It restarted while it waited there, and meshi asked for the move back by itself. It does not ask again: its old system runs, and you decide.',
    );
    expect(selectionEndsReturns([back, back], 'withdraw')).toMatch(/^They restarted while they waited there, .+: their old systems run, and you decide\.$/);
    expect(selectionEndsReturns([back, theirs], 'withdraw')).toMatch(/^1 of them restarted while it waited there, .+: its old system runs, and you decide\.$/);
  });
});
