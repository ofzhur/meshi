// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { Host, HostAction, HostRescue, Operation, PowerState } from '../api/types';
import { hold, looked, rescue } from '../test/fixtures';
import { ACTION_LABEL } from './status';
import {
  keysThatLetIn,
  leavesRescue,
  decidesThen,
  keepsDataText,
  mayBeInRescue,
  mayNotHaveLeft,
  moveWaitsFor,
  neverThere,
  placeInLine,
  readyToInstall,
  rescueLabel,
  rescueUnknown,
  selectionLeavesRescue,
  showsRescuePanel,
  stillInRescue,
  waitsInRescue,
} from './waiting';

const host = (r: Partial<HostRescue> | null, power: PowerState = 'on') => ({ rescue: r && rescue(r), power });
const ready = host({});
const silent = host({ state: 'NoAnswer', message: "nothing answers there: it may be off, or out of meshi's reach" });
const left = (message: string) => host({ state: 'NotThere', message });
// An operation left it in a rescue system that nobody made ready.
const notReady = host({ state: 'NotThere', message: 'a sentence of the host controller', runs: 'Rescue', readyAt: null });
// Nothing answered at the end of an operation, or nobody could ask what did.
const unknown = host({ state: 'NotThere', message: 'a sentence of the host controller', runs: 'Unknown' });
// Somebody asked for a restart, and nobody has seen yet what came of it.
const leavingIt = host({ state: 'NotThere', message: 'a sentence of the host controller', runs: 'Leaving' });

describe('a server that waits in the rescue system', () => {
  it('waits while it is ready there or does not answer, and in no other state', () => {
    expect(waitsInRescue(ready)).toBe(true);
    expect(waitsInRescue(silent)).toBe(true);
    expect(waitsInRescue(left('anna reset it: it starts from its disks'))).toBe(false);
    expect(waitsInRescue(notReady)).toBe(false);
    expect(waitsInRescue(host(null))).toBe(false);
    // It is moved into a fresh one, whatever held before.
    expect(waitsInRescue(host({ state: 'Moving', runs: 'Rescue' }))).toBe(false);
    // A word of a later meshi.
    expect(waitsInRescue(host({ state: 'Resting' }))).toBe(false);
  });

  // As v1alpha1.StillInRescue and v1alpha1.MayBeInRescue (api/v1alpha1/waiting_test.go).
  it.each([
    ['ready', ready, true, true],
    ['silent', silent, true, true],
    ['a rescue system that is not ready', notReady, true, true],
    ['nobody knows', unknown, false, true],
    ['somebody asked for its own system', leavingIt, false, false],
    ['it left', left('it restarted: its own system runs again'), false, false],
    ['a later word', host({ state: 'NotThere', runs: 'Moving' }), false, false],
    // While a move waits or runs, runs is what held before it.
    ['one that waited there is moved into a fresh one', host({ state: 'Moving', runs: 'Rescue' }), true, true],
    ['nobody knows, and it is moved', host({ state: 'Moving', runs: 'Unknown' }), false, true],
    ['its own system ran, and it is moved', host({ state: 'Moving', runs: '' }), false, false],
    ['a later state', host({ state: 'Resting', runs: 'Unknown' }), false, false],
    ['never there', host(null), false, false],
  ])('is in the rescue system, or may be: %s', (_, h, still, may) => {
    expect(stillInRescue(h)).toBe(still);
    expect(mayBeInRescue(h)).toBe(may);
    expect(rescueUnknown(h)).toBe(may && !still);
  });

  it.each([
    'an install runs, asked for by anna',
    'it restarts into a fresh rescue system, asked for by anna',
    'a restart that anna asked for failed, and left it in the rescue system that it had started',
    'anna asked to switch it off, and nothing says that this went through: check again whether it still waits',
  ])('goes by the word for that, whatever the message: %s', (message) => {
    expect(mayBeInRescue(left(message))).toBe(false);
    expect(stillInRescue(host({ state: 'NotThere', message, runs: 'Rescue' }))).toBe(true);
    expect(mayBeInRescue(host({ state: 'NotThere', message, runs: 'Unknown' }))).toBe(true);
  });

  it('lets in the key that the account has, and one that is not ready perhaps the one before', () => {
    expect(keysThatLetIn([ready, silent])).toBe("the account's key");
    expect(keysThatLetIn([ready, notReady])).toBe("the account's key, or the one it had before,");
    expect(keysThatLetIn([unknown])).toBe("the account's key, or the one it had before,");
  });
});

describe('a server that is to wait there', () => {
  it('is never there while nobody moved it, and says its place in the line of moves', () => {
    expect(neverThere(host({ state: 'NotThere', message: 'nobody moved it to the rescue system yet', since: null, readyAt: null, by: '' }))).toBe(true);
    expect(neverThere(left('it restarted: its own system runs again'))).toBe(false);
    expect(neverThere(unknown)).toBe(false);
    expect(neverThere(ready)).toBe(false);
    expect(neverThere(host(null))).toBe(false);
    expect([0, 1, 5].map((before) => placeInLine(host({ state: 'Moving', before })))).toEqual(['it is next', '1 move is before it', '5 moves are before it']);
    // Under way, or an answer of an older meshi.
    expect(placeInLine(host({ state: 'Moving' }))).toBe('');
    expect(placeInLine(host(null))).toBe('');
  });

  // As installableFrom (api/v1alpha1/inrescue.go).
  it('is ready for an install once it waits, and its disks are empty or decided about', () => {
    const disks = (reason: string) => ({ ...looked('data').summary, free: { status: 'False' as const, reason, message: '' } });
    for (const reason of ['Blank', 'Freed', 'Decided']) expect(readyToInstall({ ...ready, disks: disks(reason) })).toBe(true);
    for (const reason of ['Undecided', 'Changed', 'RunOut', 'Kept', 'NotLooked']) expect(readyToInstall({ ...ready, disks: disks(reason) })).toBe(false);
    expect(readyToInstall({ ...ready, disks: null })).toBe(false);
    expect(readyToInstall({ ...silent, disks: disks('Blank') })).toBe(false);
  });

  it('names a state, also one that a later meshi adds', () => {
    expect(['Ready', 'Moving', 'NoAnswer', 'NotThere', 'Resting'].map(rescueLabel)).toEqual(['ready', 'moving', 'does not answer', 'not there', 'Resting']);
  });
});

describe('what a power action does to it', () => {
  const actions = Object.keys(ACTION_LABEL) as HostAction[];
  const leaving = (h: typeof ready) => actions.filter((a) => leavesRescue(h, a) !== '');

  it('takes it out of the rescue system, but for a power-on of a server that is on', () => {
    expect(leaving(ready)).toEqual(['power-off', 'power-off-hard', 'reboot', 'reset']);
    expect(leaving(silent)).toEqual(['power-on', 'power-off', 'power-off-hard', 'reboot', 'reset']);
    expect(leavesRescue(ready, 'reboot')).toBe(
      'The server waits in the rescue system, and leaves it: it starts from its disks, and is not ready for an install then.',
    );
    expect(leavesRescue(ready, 'power-off')).toBe('The server waits in the rescue system, and leaves it: switched on again, it starts from its disks.');
    expect(leavesRescue(silent, 'power-on')).toBe(
      'The server waited in the rescue system, and does not answer there. If it is off, it starts from its disks now.',
    );
    for (const h of [ready, silent]) {
      expect(leavesRescue({ ...h, power: 'off' }, 'power-on')).toBe('The server waited in the rescue system, and is off. It starts from its disks now.');
    }
  });

  it('takes one out that is not ready there', () => {
    expect(leaving(notReady)).toEqual(['power-off', 'power-off-hard', 'reboot', 'reset']);
    expect(leavesRescue(notReady, 'reset')).toBe('The server is still in the rescue system, and leaves it: it starts from its disks.');
    expect(leavesRescue(notReady, 'power-off-hard')).toBe(
      'The server is still in the rescue system, and leaves it: switched on again, it starts from its disks.',
    );
    expect(leavesRescue({ ...notReady, power: 'off' }, 'power-on')).toBe('The server was left in the rescue system, and is off. It starts from its disks now.');
  });

  it('takes one out that may be there, also with a power-on', () => {
    expect(leaving(unknown)).toEqual(['power-on', 'power-off', 'power-off-hard', 'reboot', 'reset']);
    expect(leavesRescue(unknown, 'reboot')).toBe('The server may be in the rescue system, and leaves it then: it starts from its disks.');
    expect(leavesRescue(unknown, 'power-off')).toBe(
      'The server may be in the rescue system, and leaves it then: switched on again, it starts from its disks.',
    );
    expect(leavesRescue(unknown, 'power-on')).toBe('The server may be in the rescue system. If it is off, it starts from its disks now.');
    expect(leavesRescue({ ...unknown, power: 'off' }, 'power-on')).toBe(
      'The server may have been left in the rescue system, and is off. It starts from its disks now.',
    );
  });

  it('says nothing of a server that is not there, or that somebody asked to start from its disks', () => {
    for (const h of [host(null), leavingIt, left('it restarted: its own system runs again')]) expect(leaving(h)).toEqual([]);
  });

  it('counts the servers of a selection', () => {
    const none = host(null);
    expect(selectionLeavesRescue([none, none], 'reboot')).toBe('');
    expect(selectionLeavesRescue([ready, none], 'reboot')).toBe('1 of them is in the rescue system, and leaves it: it starts from its disks.');
    expect(selectionLeavesRescue([ready, silent, notReady, none], 'reboot')).toBe(
      '3 of them are in the rescue system, and leave it: they start from their disks.',
    );
    expect(selectionLeavesRescue([ready, silent], 'power-off')).toBe(
      '2 of them are in the rescue system, and leave it: switched on again, they start from their disks.',
    );
    expect(selectionLeavesRescue([ready, silent], 'power-on')).toBe(
      '1 of them was left in the rescue system. If it is off, it starts from its disks now.',
    );
    expect(selectionLeavesRescue([silent, { ...notReady, power: 'off' }], 'power-on')).toBe(
      '2 of them were left in the rescue system. If they are off, they start from their disks now.',
    );
  });

  it('counts those that may be there', () => {
    expect(selectionLeavesRescue([unknown, leavingIt], 'reset')).toBe(
      '1 of them may be in the rescue system, and leaves it then: it starts from its disks.',
    );
    expect(selectionLeavesRescue([unknown, unknown], 'power-off-hard')).toBe(
      '2 of them may be in the rescue system, and leave it then: switched on again, they start from their disks.',
    );
    expect(selectionLeavesRescue([ready, unknown], 'reboot')).toBe(
      '2 of them are in the rescue system, or may be, and leave it: they start from their disks.',
    );
    expect(selectionLeavesRescue([ready, unknown], 'power-on')).toBe(
      '1 of them may have been left in the rescue system. If it is off, it starts from its disks now.',
    );
    expect(selectionLeavesRescue([silent, unknown], 'power-on')).toBe(
      '2 of them were left in the rescue system, or may have been. If they are off, they start from their disks now.',
    );
  });
});

/** An operation of a host, and how it stands. */
const operation = (over: Partial<Operation>): Operation => ({
  id: '7q2t9k3x1m5a8', action: 'acquire-rescue', state: 'Pending', message: '', requestedBy: 'user:anna', requestedAt: null,
  startedAt: null, finishedAt: null, step: '', stepIndex: 0, stepCount: 0, progress: '', cleanup: false, ...over,
});

describe('a move that waits for its turn', () => {
  it('waits for what the queue says', () => {
    const waitsFor = (message: string, over: Partial<Operation> = {}) => moveWaitsFor({ lastOperation: operation({ message, ...over }) });
    const three = 'meshi moves at most 3 servers of an account at a time, now web-01, web-02 and db-01';
    expect(waitsFor(`it is the next move of the account: ${three}`)).toBe(three);
    expect(waitsFor(`1 move of the account is before it: ${three}`)).toBe(three);
    const hour = '3 moves an hour, as Robot allows 200 requests an hour and listing 40 servers takes 82 of them; the next starts at 14:05 UTC at the earliest';
    expect(waitsFor(`12 moves of the account are before it: ${hour}`)).toBe(hour);
    expect(waitsFor('')).toBe('');
    expect(waitsFor('meshi is busy: later')).toBe('');
    expect(waitsFor(`it is the next move of the account: ${three}`, { state: 'Running' })).toBe('');
    expect(moveWaitsFor({ lastOperation: null })).toBe('');
  });
});

describe('a server that somebody asked to leave the rescue system', () => {
  it('may be there still until somebody has seen another system, unless it was reset', () => {
    const at = (over: Partial<Operation> | null, h = leavingIt) => mayNotHaveLeft({ ...h, lastOperation: over && operation(over) });
    expect(at({ action: 'reboot', state: 'Succeeded' })).toBe(true);
    expect(at({ action: 'acquire-rescue', state: 'Failed' })).toBe(true);
    expect(at({ action: 'reset', state: 'Failed' })).toBe(true);
    expect(at(null)).toBe(true);
    expect(at({ action: 'reset', state: 'Succeeded' })).toBe(false);
    for (const h of [ready, silent, unknown, left('it restarted: its own system runs again')]) expect(at(null, h)).toBe(false);
  });
});

describe('the panel Rescue system', () => {
  it('is there for a server that was there once, and for a Pending host that its account wants there', () => {
    const never = host({ state: 'NotThere', since: null, readyAt: null, runs: '', by: '' });
    expect(showsRescuePanel({ ...never, phase: 'Available' })).toBe(false);
    expect(showsRescuePanel({ ...never, phase: 'Pending' })).toBe(true);
    expect(showsRescuePanel({ ...ready, phase: 'Available' })).toBe(true);
    expect(showsRescuePanel({ rescue: null, phase: 'Pending' })).toBe(false);
  });
});

describe('who decides about the disks of a server that waits', () => {
  it.each([
    ['Blank', 'no'],
    ['Freed', 'no'],
    ['Decided', 'no'],
    // Decided, and no host is Available with that decision.
    ['KeepsData', 'again'],
    ['Undecided', 'yes'],
    ['Changed', 'yes'],
    ['RunOut', 'yes'],
    ['NotLooked', 'perhaps'],
  ] as const)('somebody, where %s: %s', (reason, want) => {
    const { summary } = looked('data');
    expect(decidesThen({ disks: { ...summary, free: { status: 'False', reason, message: '' } } })).toBe(want);
  });

  it('perhaps, where nobody has looked at them', () => expect(decidesThen({ disks: null })).toBe('perhaps'));
});

describe('a server whose data is to be kept', () => {
  const kept = (h: Pick<Host, 'rescue'>, over: Partial<Host> = {}) =>
    keepsDataText({ hold: null, disks: { ...looked('data').summary, free: { status: 'False', reason: 'KeepsData', message: '' } }, ...h, ...over });
  const why =
    'Its data is to be kept: the install for that starts from the system on its disks, not from the rescue system, and the host is not Available there.';

  it('is told to be installed on without the move, or from its disks first where it is there', () => {
    for (const h of [host(null), unknown, leavingIt]) {
      expect(kept(h)).toBe(`${why} Install without moving it there, or decide something else about its disks.`);
    }
    for (const h of [ready, silent, notReady]) {
      expect(kept(h)).toBe(`${why} Start it from its disks and install then, or decide something else about its disks.`);
    }
  });

  it('is told nothing while its host is held for an install: one that failed while it wrote goes on in the rescue system', () => {
    expect(kept(notReady, { hold: hold({ reason: 'Install' }) })).toBe('');
    expect(kept(host(null), { disks: looked('data').summary })).toBe('');
    expect(kept(host(null), { disks: null })).toBe('');
  });
});
