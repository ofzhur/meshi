// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { HostAction, HostDetail, Operation, OperationState } from '../api/types';
import { hosts } from '../test/fixtures';
import { installProblem } from './install';
import { loginProblem } from './login';
import { busyProblem, powerProblem } from './power';

const asked = (action: HostAction, state: OperationState): HostDetail => {
  const lastOperation: Operation = {
    id: '7q2t9k3x1m5a8', action, state, message: '', requestedBy: 'user:anna', requestedAt: null, startedAt: null, finishedAt: null,
    step: '', stepIndex: 0, stepCount: 0, progress: '', cleanup: false,
  };
  return { ...hosts()[0]!, lastOperation };
};

describe('what another operation is in the way of', () => {
  it('says of a move that waits for its turn that nothing runs, and how to get past it', () => {
    const want = 'A move to the rescue system waits for its turn: cancel it first';
    const host = asked('acquire-rescue', 'Pending');
    expect(busyProblem(host)).toBe(want);
    expect(powerProblem(host, true)).toBe(want);
    expect(installProblem(host, undefined, true)).toBe(want);
    expect(loginProblem(host)).toBe(want);
  });

  it.each([
    ['acquire-rescue', 'Running'],
    ['inspect', 'Pending'],
    ['install', 'Running'],
  ] as const)('says that %s is under way: %s', (action, state) => {
    expect(busyProblem(asked(action, state))).toBe('An operation is running on this host');
  });

  it('lets what decides what the server runs take the place of a move back that meshi asked for, and nothing else', () => {
    const move = asked('acquire-rescue', 'Pending');
    const host = { ...move, lastOperation: { ...move.lastOperation!, requestedBy: 'meshi', reason: 'restarted' } };
    expect(busyProblem(host)).toBe('The server restarted, and meshi moves it back to the rescue system: cancel that first, or wait for it');
    expect(busyProblem(host, true)).toBeUndefined();
    expect(powerProblem(host, true)).toBeUndefined();
    expect(loginProblem(host)).toBeNull();
    // Once it runs it is an operation like any other.
    const runs = { ...host, lastOperation: { ...host.lastOperation, state: 'Running' as const } };
    expect(busyProblem(runs, true)).toBe('An operation is running on this host');
  });

  it.each(['Succeeded', 'Failed'] as const)('says nothing of one that ended: %s', (state) => {
    expect(busyProblem(asked('acquire-rescue', state))).toBeUndefined();
    expect(busyProblem({ lastOperation: null })).toBeUndefined();
  });
});
