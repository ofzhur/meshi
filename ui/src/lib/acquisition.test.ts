// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { ACQUISITION_STATES } from '../api/types';
import {
  ACQUISITION_LABEL,
  acquisitionLabel,
  checkAcceptNote,
  checkLabel,
  countsNotAcquired,
  isAcceptable,
  isNotAcquired,
  notAcquiredQuery,
} from './acquisition';

describe('acquisition states', () => {
  it('names every state, and one of a later meshi by itself', () => {
    expect(ACQUISITION_STATES.map(acquisitionLabel)).toEqual(ACQUISITION_STATES.map((s) => ACQUISITION_LABEL[s]));
    expect(acquisitionLabel('inProgress')).toBe('acquiring');
    expect(acquisitionLabel('held')).toBe('held');
    expect(acquisitionLabel('')).toBe('');
    expect(checkLabel('diskCount')).toBe('The number of disks');
    expect(checkLabel('raid')).toBe('raid');
  });

  it('says which keep a host from being Available, and which a person may accept', () => {
    expect(ACQUISITION_STATES.filter(isNotAcquired)).toEqual(['waiting', 'inProgress', 'failed', 'ruledOut']);
    expect(ACQUISITION_STATES.filter(isAcceptable)).toEqual(['waiting', 'failed', 'ruledOut']);
    expect(isNotAcquired('')).toBe(false);
  });

  it('counts the hosts neither archived nor Missing', () => {
    const acquisition = { state: 'waiting' as const, message: '', arrival: '' as const };
    expect(countsNotAcquired({ acquisition, phase: 'Pending' })).toBe(true);
    expect(countsNotAcquired({ acquisition, phase: 'Claimed' })).toBe(true);
    expect(countsNotAcquired({ acquisition, phase: 'Archived' })).toBe(false);
    expect(countsNotAcquired({ acquisition, phase: 'Missing' })).toBe(false);
    expect(countsNotAcquired({ acquisition: { state: 'acquired', message: '', arrival: '' }, phase: 'Available' })).toBe(false);
  });

  it('links to the hosts not acquired', () => {
    expect(notAcquiredQuery({})).toBe('/?acquisition=waiting,inProgress,failed,ruledOut');
    expect(notAcquiredQuery({ account: 'robot-main' })).toBe('/?account=robot-main&acquisition=waiting,inProgress,failed,ruledOut');
    expect(notAcquiredQuery({ namespace: 'lab', account: 'robot-lab' })).toBe(
      '/?namespace=lab&account=robot-lab&acquisition=waiting,inProgress,failed,ruledOut',
    );
  });
});

describe('the note of an accept', () => {
  it('is one line of 1 to 256 bytes', () => {
    expect(checkAcceptNote('one disk is gone')).toBeNull();
    expect(checkAcceptNote('  ')).toBe('say why the host is accepted');
    expect(checkAcceptNote(`  ${'x'.repeat(256)}  `)).toBeNull();
    expect(checkAcceptNote('x'.repeat(257))).toBe('is longer than 256 bytes');
    // Bytes, not characters.
    expect(checkAcceptNote('ü'.repeat(129))).toBe('is longer than 256 bytes');
    expect(checkAcceptNote('a\nb')).toBe('must be one line of text');
  });
});
