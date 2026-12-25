// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { NOT_ACQUIRED, type Host, type HostAcquisition, type HostAction, type HostRescue, type Operation, type PowerState } from '../api/types';
import { hold, looked, rescue } from '../test/fixtures';
import { ACTION_LABEL } from './status';
import {
  keysThatLetIn,
  leavesRescue,
  cannotKeepThere,
  decidesThen,
  keepsDataText,
  keepsFromDisksText,
  keepsThere,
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
  whyNotKept,
  whyNotThere,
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
    // Disk by disk, and something stays on them.
    ['KeepsData', 'no'],
    ['Undecided', 'yes'],
    ['Changed', 'yes'],
    ['RunOut', 'yes'],
    ['NotLooked', 'perhaps'],
  ] as const)('somebody, where %s: %s', (reason, want) => {
    const { summary } = looked('data');
    expect(decidesThen({ disks: { ...summary, free: { status: 'False', reason, message: '' } } })).toBe(want);
  });

  it('perhaps, where nobody has looked at them', () => expect(decidesThen({ disks: null })).toBe('perhaps'));

  it('nobody where the data is to be kept and the system replaced, once that can start there', () => {
    const disks = { ...looked('keep').summary, way: 'keep', free: { status: 'False', reason: 'KeepsData', message: '' } } as const;
    expect(decidesThen({ disks })).toBe('again');
    const at = (r: Partial<HostRescue>) => readyToInstall({ ...host({ ...ready.rescue!, ...r }), disks });
    expect(at({ clean: true })).toBe(true);
    for (const clean of [false, null]) expect(at({ clean })).toBe(false);
    expect(at({ clean: true, state: 'NoAnswer' })).toBe(false);
  });
});

describe('a server whose data is to be kept', () => {
  const summary = { ...looked('keep').summary, way: 'keep' };
  const says = (message: string) => ({ ...summary, free: { status: 'False', reason: 'KeepsData', message } }) as const;
  const acquisition = (state: HostAcquisition['state']): HostAcquisition => ({ state, message: '', arrival: '' });
  const kept = (h: Pick<Host, 'rescue'>, over: Partial<Pick<Host, 'acquisition' | 'hold' | 'disks' | 'power'>> = {}) => ({
    acquisition: acquisition('acquired'), hold: null, disks: says(''), power: 'on' as const, ...h, ...over,
  });
  const shut = (clean: boolean | null, h: Pick<Host, 'rescue'> = ready) => host({ ...h.rescue!, clean });
  const THEN =
    "start it from its disks, and install once its system runs: the install shuts it down cleanly itself. Where the account's key does not get in there, have it wait in the rescue system again first, without a reset";
  const WHY = `nobody knows whether its old system was shut down cleanly: ${THEN}`;

  it('is told that it needs no move, and that an install can start from there where the move shuts it down', () => {
    const move =
      ' After the move an install can start from the rescue system, if the server shuts down for it. Where it is reset instead, it has to start from its disks once more before the install.';
    const nobodyMovedIt = host({ state: 'NotThere', message: 'nobody moved it to the rescue system yet', since: null, readyAt: null, by: '' });
    for (const h of [host(null), nobodyMovedIt]) {
      expect(keepsDataText(kept(h))).toBe(`Its data is to be kept. It can be installed as it is, without a move to the rescue system.${move}`);
    }
  });

  it('is told that meshi has to know the system that shuts down, where the server was in the rescue system before', () => {
    const known = 'if meshi finds its old system by the host key, and that shuts down for it.';
    const last = 'it has to start from its disks once more before the install.';
    const move = ` After the move an install can start from the rescue system, ${known} Otherwise, or where it is reset, ${last}`;
    for (const h of [left('it restarted: its own system runs again'), leavingIt]) {
      expect(keepsDataText(kept(h))).toBe(`Its data is to be kept. It can be installed as it is, without a move to the rescue system.${move}`);
    }
    // where it may be there, the install asks first
    expect(keepsDataText(kept(unknown))).toBe(`Its data is to be kept.${move}`);
    expect(keepsDataText(kept(shut(true, silent)))).toBe(
      `Its data is to be kept. Nothing answers in the rescue system now: once that answers again, an install can start there without a move. After a move one can start there if that system is found again, or ${known} Otherwise, or where the old system is reset, ${last}`,
    );
    for (const h of [shut(true, silent), unknown]) expect(keepsDataText(kept(h, { power: 'off' }))).toMatch(/^Its data is to be kept\. The server is off, /);
  });

  it('is told that it is acquired first, where the API refuses an install until then', () => {
    for (const state of NOT_ACQUIRED) {
      expect(keepsDataText(kept(host(null), { acquisition: acquisition(state) }))).toMatch(
        /^Its data is to be kept\. Once it is acquired or accepted, it can be installed as it is, without a move to the rescue system\. After the move /,
      );
    }
    for (const state of ['', 'overridden', 'notRequired'] as const) expect(keepsDataText(kept(host(null), { acquisition: acquisition(state) }))).toContain(' It can be installed as it is, ');
  });

  it('is told that an install can start once its old system runs, where it leaves the rescue system', () => {
    const can = "An install that keeps its data can start once the old system runs and lets the account's key in";
    for (const clean of [true, false, null]) {
      const h = kept(shut(clean), { disks: says(`its data is to be kept, and an install cannot start in the rescue system: ${WHY}`) });
      expect(keepsFromDisksText(h)).toBe(can);
      for (const action of ['reboot', 'reset'] as const) {
        expect(leavesRescue(h, action, keepsFromDisksText(h))).toBe(`The server waits in the rescue system, and leaves it: it starts from its disks. ${can}.`);
      }
    }
    // every other is not ready for an install then
    const half = 'its data is to be kept, and an install cannot start in the rescue system: an earlier install may have left its disks half-written, and what the installer saved is gone: switch it off, then install again';
    for (const over of [{ disks: says(half) }, { hold: hold({ reason: 'Install' as const }) }, { acquisition: acquisition('ruledOut') }, { disks: looked('data').summary }, { disks: null }]) {
      expect(keepsFromDisksText(kept(ready, over))).toBe('');
    }
  });

  it('is told that no install can start there where the server is off before the move', () => {
    expect(keepsDataText(kept(host(null), { power: 'off' }))).toBe(
      'Its data is to be kept. It can be installed as it is, without a move to the rescue system. The server is off, so that nobody would know there how its old system ended: after the move no install that keeps the data can start, until the server has run from its disks once more.',
    );
  });

  it('is told why, also before anybody decided about its disks', () => {
    expect(whyNotThere(shut(false))).toBe(`its old system was not shut down cleanly, as it was reset, or its power cut, while it ran: ${THEN}`);
    expect(whyNotThere(shut(null))).toBe(WHY);
    expect(whyNotThere(shut(null, silent))).toBe(WHY);
    expect(whyNotThere(shut(true, notReady))).toBe(`the rescue system that it is in is not ready for an install: have it wait there again, then install; or ${THEN}`);
    for (const h of [shut(true), shut(true, silent), host(null), unknown, leavingIt]) expect(whyNotThere(h)).toBe('');
  });

  it('is told nothing more where it waits there and its old system shut down before', () => {
    for (const h of [shut(true), shut(true, silent)]) {
      expect(keepsThere(h)).toBe(true);
      expect(cannotKeepThere(kept(h))).toBe(false);
    }
    expect(keepsDataText(kept(shut(true)))).toBe('');
  });

  it('is told why an install cannot start there, and what to do', () => {
    const disks = says(`its data is to be kept, and an install cannot start in the rescue system: ${WHY}`);
    for (const h of [shut(false), shut(null), shut(null, silent), shut(true, notReady)]) {
      expect(keepsThere(h)).toBe(false);
      expect(cannotKeepThere(kept(h, { disks }))).toBe(true);
      expect(keepsDataText(kept(h, { disks }))).toBe(`Its data is to be kept, and an install cannot start in the rescue system: ${WHY}.`);
    }
    // the disks may be half-written, which the server's place does not tell
    expect(cannotKeepThere(kept(shut(true), { disks }))).toBe(true);
    expect(whyNotKept(disks.free.message)).toBe(WHY);
    expect(whyNotKept('its data is to be kept: it can be installed, not claimed')).toBe('');
    expect(whyNotKept(undefined)).toBe('');
  });

  it('is told nothing while its host is held for an install: one that failed while it wrote goes on in the rescue system', () => {
    expect(keepsDataText(kept(notReady, { hold: hold({ reason: 'Install' }) }))).toBe('');
    expect(cannotKeepThere(kept(notReady, { hold: hold({ reason: 'Install' }) }))).toBe(false);
    expect(keepsDataText(kept(host(null), { disks: looked('data').summary }))).toBe('');
    expect(keepsDataText(kept(host(null), { disks: null }))).toBe('');
  });
});
