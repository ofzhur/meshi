// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { Operation } from '../api/types';
import { giveBack } from '../test/mockGiveBack';
import { giveBackLine, isGivenBack } from './giveBack';
import { isCancellable, stepText } from './status';

const consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'md-0-abc' };

describe('the line of a host that is given back', () => {
  it.each([
    ['how much is erased, rounded down', giveBack(), 'being erased, 31 %'],
    ['no share before the erase has a size', giveBack({ done: 0, total: 0 }), 'being erased'],
    ['all of it while the disks are read back', giveBack({ done: 1_024_000_000_001 }), 'being erased, 100 %'],
    [
      'when an erase is tried again, and why',
      giveBack({ state: 'Waiting', tries: 1, nextAt: '2026-12-12T14:20:00Z', message: 'S3Z9NB0K: input/output error at 12 %' }),
      'erasing failed, tries again at 14:20: S3Z9NB0K: input/output error at 12 %',
    ],
    [
      'the same of a try that did not come to an erase',
      giveBack({ state: 'Waiting', tries: 2, done: 0, total: 0, nextAt: '2026-12-12T14:20:00Z', message: 'the rescue system did not answer' }),
      'giving it back failed, tries again at 14:20: the rescue system did not answer',
    ],
    ['what it waits for', giveBack({ state: 'Waiting', message: 'account robot-main is paused: resume it' }), 'to be given back: account robot-main is paused: resume it'],
    ['that the old system is stopped first', giveBack({ state: 'Stopping', done: 0, total: 0 }), "being given back: the cluster's system is being stopped"],
    ['a state of a later meshi', giveBack({ state: 'Moving', message: 'on its way' }), 'being given back: on its way'],
  ])('says %s', (_, g, line) => {
    expect(isGivenBack({ consumer, giveBack: g })).toBe(true);
    expect(giveBackLine({ consumer, giveBack: g })).toBe(line);
  });

  it('is not there for a host that is not given back, now or any more', () => {
    for (const host of [
      { consumer, giveBack: null },
      { consumer },
      { consumer, giveBack: giveBack({ state: 'Ended', message: 'the claim of default/md-0-xyz ended' }) },
      { consumer: null, giveBack: giveBack() },
    ]) {
      expect(isGivenBack(host)).toBe(false);
      expect(giveBackLine(host)).toBe('');
    }
  });
});

describe('the operation give-back', () => {
  const op: Operation = {
    id: '7q2t9k3x1m5a8', action: 'give-back', state: 'Running', message: '', requestedBy: 'anna', requestedAt: '2026-12-12T09:30:00Z',
    startedAt: '2026-12-12T09:30:00Z', finishedAt: null, step: 'erase', stepIndex: 5, stepCount: 10, progress: '', cleanup: false,
  };

  it('is cancelled by nobody', () => {
    expect(isCancellable(op)).toBe(false);
    expect(isCancellable({ ...op, state: 'Pending', step: '' })).toBe(false);
  });

  it('has names for its steps', () => {
    expect(stepText(op)).toBe('step 5 of 10: erasing the disks');
    expect(stepText({ ...op, cleanup: true, step: 'switch-off', stepIndex: 1, stepCount: 2 })).toBe('cleaning up, 1 of 2: switching the server off');
  });
});
