// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { HostAction, HostRescue, PowerState } from '../api/types';
import { rescue } from '../test/fixtures';
import { ACTION_LABEL } from './status';
import { keysThatLetIn, leavesRescue, mayBeInRescue, rescueUnknown, selectionLeavesRescue, stillInRescue, waitsInRescue } from './waiting';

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
    // A word of a later meshi.
    expect(waitsInRescue(host({ state: 'Moving' }))).toBe(false);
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
    ['a later state', host({ state: 'Moving', runs: 'Unknown' }), false, false],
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
