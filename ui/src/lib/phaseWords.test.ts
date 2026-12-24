// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { HOST_PHASES, type DisksFree, type DisksSummary, type Host, type HostAcquisition } from '../api/types';
import { hosts, NO_DECISION, rescue } from '../test/fixtures';
import { beforeStep, phaseWords } from './phaseWords';

const catalog = hosts()[0]!.hardware!;
const looked = { ...catalog, source: 'ssh' as const };

const acquisition = (state: HostAcquisition['state'], arrival: HostAcquisition['arrival'] = ''): HostAcquisition => ({
  state,
  message: `why it is ${state}`,
  arrival,
});

const host = (over: Partial<Host> = {}): Host => ({
  ...hosts()[0]!,
  phase: 'Pending',
  detailsUpdated: '2026-12-12T09:00:00Z',
  acquisition: acquisition('notRequired'),
  disks: null,
  ...over,
});

const text = (over: Partial<Host>) => phaseWords(host(over))?.text ?? null;

/** What meshi knows of a host's disks, with the condition DisksFree as given. */
function disks(reason: string, over: Partial<DisksSummary> = {}): DisksSummary {
  const status: DisksFree['status'] = ['Blank', 'Freed'].includes(reason) ? 'True' : reason === 'NotLooked' ? 'Unknown' : 'False';
  return {
    word: 'has-data',
    sentence: 'Debian 13',
    count: 2,
    size: 1024e9,
    at: '2026-12-12T09:00:00Z',
    from: 'running',
    shape: '',
    reason: '',
    ...NO_DECISION,
    gate: true,
    free: { status, reason, message: `why it is ${reason}` },
    waits: ['Undecided', 'Changed', 'RunOut'].includes(reason),
    ...over,
  };
}

describe('the words beside the phase', () => {
  it('says first that the details are not read, which nobody can do anything about', () => {
    const words = phaseWords(host({ detailsUpdated: null, acquisition: acquisition('waiting', 'Before'), disks: disks('Undecided') }));
    expect(words).toMatchObject({ text: 'reading its details', place: '' });
  });

  it('asks a person to look at a server that was there before, then to take it or leave it alone', () => {
    const before = acquisition('waiting', 'Before');
    expect(phaseWords(host({ acquisition: before }))).toEqual({ text: 'look at it first', tone: 'info', why: 'why it is waiting', place: 'next-step' });
    expect(phaseWords(host({ acquisition: before, hardware: null }))?.text).toBe('look at it first');
    // The look found something on the disks: that is asked once the server is taken.
    expect(phaseWords(host({ acquisition: before, hardware: looked, disks: disks('Undecided', { gate: false }) }))).toMatchObject({
      text: 'looked at: take it or leave it alone',
      place: 'next-step',
    });
  });

  it.each([
    ['waiting', '', 'waiting for acquisition'],
    ['inProgress', '', 'acquiring'],
    ['failed', '', 'acquisition failed'],
    ['ruledOut', '', 'ruled out'],
    // Somebody asked for it: how it went says more than that the server was there.
    ['inProgress', 'Before', 'acquiring'],
    ['failed', 'Before', 'acquisition failed'],
    ['ruledOut', 'Before', 'ruled out'],
  ] as const)('says how the acquisition stands that is %s (%s), before the disks', (state, arrival, want) => {
    expect(phaseWords(host({ acquisition: acquisition(state, arrival), hardware: looked, disks: disks('Undecided') }))).toMatchObject({
      text: want,
      why: `why it is ${state}`,
      place: 'acquisition',
    });
  });

  it.each([
    ['Undecided', 'decide about its disks'],
    ['Changed', 'decide about its disks'],
    ['RunOut', 'decide about its disks'],
    // Nobody could read them.
    ['NotLooked', 'decide about its disks'],
    ['KeepsData', 'its data is to be kept'],
    ['Decided', 'decided, not free for others'],
  ])('says what the disks keep a host for that is taken: %s', (reason, want) => {
    expect(phaseWords(host({ acquisition: acquisition('acquired', 'Before'), hardware: looked, disks: disks(reason) }))).toMatchObject({
      text: want,
      why: `why it is ${reason}`,
      place: 'disks-decision',
    });
  });

  it('says it of data that somebody decided to keep without the gate too', () => {
    expect(text({ disks: disks('KeepsData', { gate: false, way: 'keep' }) })).toBe('its data is to be kept');
    expect(text({ disks: disks('NotLooked', { gate: false, way: 'keep' }) })).toBe('decide about its disks');
    expect(text({ disks: disks('NotLooked', { gate: false }) })).toBeNull();
  });

  it('says nothing beside a phase that waits for nothing', () => {
    expect(text({ disks: disks('Freed') })).toBeNull();
    for (const phase of HOST_PHASES.filter((p) => p !== 'Pending')) {
      expect(text({ phase, acquisition: acquisition('waiting', 'Before'), detailsUpdated: null })).toBeNull();
      expect(text({ phase, disks: disks('Decided') })).toBeNull();
    }
  });

  it('asks for the decision beside other phases too: an Available server may have an old system on its disks', () => {
    expect(text({ phase: 'Available', disks: disks('Undecided', { gate: false }) })).toBe('decide about its disks');
    // As the API says it: nobody decides about a server that is claimed or left alone.
    expect(text({ phase: 'Claimed', disks: disks('Undecided', { waits: false }) })).toBeNull();
  });
});

describe('the words beside the phase of a server that waits in the rescue system', () => {
  const ready = rescue();
  const silent = rescue({ state: 'NoAnswer', message: 'nothing answers there' });

  it('say that it is ready there, also beside other phases, and lead to its panel', () => {
    expect(phaseWords(host({ phase: 'Available', rescue: ready }))).toEqual({
      text: 'ready in the rescue system',
      tone: 'info',
      why: 'ready in the rescue system',
      place: 'rescue-system',
    });
    for (const phase of ['Pending', 'Available', 'Maintenance', 'Held', 'Claimed'] as const) {
      expect(text({ phase, rescue: ready })).toBe('ready in the rescue system');
    }
    // meshi does not look at these: what it knew says nothing of now.
    for (const phase of ['Missing', 'Archived'] as const) {
      expect(text({ phase, rescue: ready })).toBeNull();
      expect(text({ phase, rescue: silent })).toBeNull();
    }
  });

  it('say first what a person is to do, and before the disks that it does not answer', () => {
    const undecided = disks('Undecided', { gate: false });
    expect(phaseWords(host({ phase: 'Available', rescue: ready, disks: undecided }))).toMatchObject({
      text: 'in the rescue system: decide about its disks',
      tone: 'warning',
      place: 'disks-decision',
    });
    expect(text({ phase: 'Pending', rescue: ready, disks: disks('Decided') })).toBe('in the rescue system: decided, not free for others');
    expect(phaseWords(host({ phase: 'Available', rescue: silent, disks: undecided }))).toEqual({
      text: 'does not answer in the rescue system',
      tone: 'warning',
      why: 'nothing answers there',
      place: 'rescue-system',
    });
    expect(text({ acquisition: acquisition('ruledOut'), rescue: silent })).toBe('ruled out');
    expect(text({ acquisition: acquisition('waiting', 'Before'), rescue: silent })).toBe('look at it first');
  });

  it('are gone once it left the rescue system', () => {
    expect(text({ phase: 'Available', rescue: rescue({ state: 'NotThere', message: 'anna reset it' }) })).toBeNull();
    expect(text({ phase: 'Available', rescue: rescue({ state: 'Moving' }) })).toBeNull();
  });
});

describe('whose turn it is with a server that was there before', () => {
  it('is a person until somebody takes it', () => {
    const step = (over: Partial<Host>) => beforeStep(host({ acquisition: acquisition('waiting', 'Before'), ...over }));
    expect(step({})).toBe('look');
    expect(step({ hardware: looked })).toBe('decide');
    expect(step({ detailsUpdated: null })).toBeNull();
    expect(step({ phase: 'Held' })).toBeNull();
    expect(step({ acquisition: acquisition('waiting') })).toBeNull();
    expect(step({ acquisition: acquisition('grandfathered', 'Before') })).toBeNull();
  });
});
