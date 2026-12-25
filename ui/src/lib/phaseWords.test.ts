// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { HOST_PHASES, type DisksFree, type DisksSummary, type Host, type HostAcquisition, type HostRescue, type Operation } from '../api/types';
import { hosts, NO_DECISION, rescue } from '../test/fixtures';
import { availableHelp, availableTone, beforeStep, phaseWords } from './phaseWords';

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

/** An acquisition through the rescue system that starts the server from its disks again. */
const acquiring = (over: Partial<Operation> = {}): Operation => ({
  id: '7q2t9k3x1m5a8', action: 'acquire-rescue', state: 'Running', message: '', requestedBy: 'user:anna', requestedAt: null,
  startedAt: null, finishedAt: null, step: 'enter-rescue', stepIndex: 2, stepCount: 6, progress: '', cleanup: false, ...over,
});

/** What the API says of a server that nobody moved, and whose host asks for a move. */
const neverMoved = (over: Partial<HostRescue> = {}): HostRescue =>
  rescue({ state: 'NotThere', message: 'nobody moved it to the rescue system yet', since: null, readyAt: null, by: '', ...over });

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
    for (const phase of HOST_PHASES.filter((p) => p !== 'Pending' && p !== 'Available')) {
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
    for (const phase of ['Maintenance', 'Held', 'Claimed'] as const) {
      expect(text({ phase, rescue: rescue({ state: 'NotThere', message: 'anna reset it' }) })).toBeNull();
    }
    expect(text({ rescue: rescue({ state: 'NotThere', message: 'anna reset it' }) })).toBeNull();
  });

  it('say that it moves there, or how many moves are before it, before everything else but its details', () => {
    const moving = (before?: number) => rescue({ state: 'Moving', message: 'it is on its way', ...(before === undefined ? {} : { before }) });
    const was = { acquisition: acquisition('waiting', 'Before'), disks: disks('Undecided') };
    expect(phaseWords(host({ ...was, rescue: moving() }))).toEqual({
      text: 'moving to the rescue system',
      tone: 'accent',
      why: 'it is on its way',
      place: 'rescue-system',
    });
    expect(text({ ...was, rescue: moving(0) })).toBe('waits to move to the rescue system: it is next');
    expect(text({ ...was, rescue: moving(1) })).toBe('waits to move to the rescue system: 1 move is before it');
    expect(text({ ...was, phase: 'Available', rescue: moving(4) })).toBe('waits to move to the rescue system: 4 moves are before it');
    expect(text({ ...was, detailsUpdated: null, rescue: moving() })).toBe('reading its details');
    // and of a move that meshi asked for by itself, that the server restarted
    const own = (state: Operation['state']) => acquiring({ state, requestedBy: 'meshi', reason: 'restarted' });
    expect(text({ ...was, rescue: moving(2), lastOperation: own('Pending') })).toBe('restarted, waits to be moved back: 2 moves are before it');
    expect(text({ ...was, rescue: moving(), lastOperation: own('Running') })).toBe('restarted, moving back to the rescue system');
  });
});

describe('the words beside the phase in an account that requires the rescue system', () => {
  const conditions: Host['conditions'] = [{ type: 'InRescue', status: 'False', reason: 'NotThere', message: '', lastTransitionTime: null }];
  const notThere = rescue({ state: 'NotThere', message: 'nobody moved it to the rescue system yet', since: null, readyAt: null, by: '' });
  const required = (over: Partial<Host>) => host({ conditions, rescue: notThere, acquisition: acquisition('acquired'), ...over });

  it('say where the server is not, before what its disks wait for', () => {
    expect(phaseWords(required({ disks: disks('Undecided') }))).toEqual({
      text: 'not in the rescue system',
      tone: 'info',
      why: 'nobody moved it to the rescue system yet',
      place: 'rescue-system',
    });
    expect(phaseWords(required({ ipv4: '' }))).toMatchObject({ text: 'cannot wait in the rescue system', tone: 'warning', place: 'rescue-system' });
    // Nobody is to do anything about these.
    for (const phase of ['Held', 'Claimed', 'Maintenance', 'Missing'] as const) expect(phaseWords(required({ phase }))).toBeNull();
  });

  it('say that the move there failed, and why, as the API tells it', () => {
    const message = 'worker-07 was asked to shut down, and still ran 15 minutes later. Shut it down yourself and try again, or allow the reset; cleanup: done';
    const words = (host: Partial<Host> = {}) => phaseWords(required({ moveFailed: message, ...host }));
    expect(words({ disks: disks('Undecided') })).toEqual({
      text: 'the move to the rescue system failed',
      tone: 'warning',
      why: message,
      place: 'rescue-system',
    });
    // Also where another operation is the last one by now.
    expect(words({ lastOperation: acquiring({ action: 'inspect', state: 'Succeeded' }) })?.text).toBe('the move to the rescue system failed');
    expect(words({ moveFailed: '' })).toMatchObject({ text: 'not in the rescue system', tone: 'info' });
    // An older meshi's word is missing.
    expect(words({ moveFailed: undefined })).toMatchObject({ text: 'not in the rescue system', tone: 'info' });
    // Also where its data is to be kept: an install for that starts from there as well.
    expect(words({ disks: disks('KeepsData', { way: 'keep' }) })?.text).toBe('the move to the rescue system failed');
    // That it is there is still what counts.
    expect(words({ rescue: rescue() })?.text).toBe('ready in the rescue system');
  });

  it('lead to the move there also where its data is to be kept, and out of there where no install keeps it', () => {
    const keeps = { disks: disks('KeepsData', { way: 'keep' }) };
    expect(phaseWords(required(keeps))).toMatchObject({ text: 'not in the rescue system', place: 'rescue-system' });
    expect(phaseWords(required({ ...keeps, acquisition: acquisition('waiting', 'Before'), hardware: looked }))).toMatchObject({
      text: 'looked at: make it ready or leave it alone',
      place: 'next-step',
    });
    // Where the server is stays the first thing to know of these.
    expect(text({ ...keeps, conditions, rescue: rescue({ state: 'NoAnswer' }) })).toBe('does not answer in the rescue system');
    expect(phaseWords(required({ ...keeps, ipv4: '' }))?.text).toBe('cannot wait in the rescue system');
    // Its old system shut down before: ready, and for nobody else.
    expect(phaseWords(host({ ...keeps, phase: 'Available', conditions, rescue: rescue() }))).toMatchObject({
      text: 'ready in the rescue system, not free for others',
      why: 'why it is KeepsData',
      place: 'rescue-system',
    });
    expect(text({ ...keeps, rescue: rescue() })).toBe('in the rescue system: its data is to be kept');
    for (const clean of [false, null]) {
      expect(phaseWords(required({ ...keeps, rescue: rescue({ clean }) }))).toEqual({
        text: 'in the rescue system: no install there keeps its data',
        tone: 'warning',
        why: 'why it is KeepsData',
        place: 'rescue-system',
      });
    }
    // Where nothing before it says where the server is, it does.
    const left = rescue({ state: 'NotThere', runs: 'Rescue', message: 'a move failed, and left it in the rescue system', readyAt: null });
    expect(phaseWords(host({ ...keeps, phase: 'Pending', rescue: left }))).toEqual({
      text: 'no install in the rescue system keeps its data',
      tone: 'warning',
      why: 'why it is KeepsData',
      place: 'rescue-system',
    });
  });

  it('ask for a look first, and then to make it ready: being taken is not enough', () => {
    const before = acquisition('waiting', 'Before');
    expect(phaseWords(required({ acquisition: before }))).toMatchObject({ text: 'look at it first', place: 'next-step' });
    expect(phaseWords(required({ acquisition: before, hardware: looked }))).toMatchObject({
      text: 'looked at: make it ready or leave it alone',
      place: 'next-step',
    });
    // meshi neither looks at one without an address nor moves it.
    expect(phaseWords(required({ acquisition: before, ipv4: '' }))).toMatchObject({ text: 'cannot wait in the rescue system', place: 'next-step' });
  });
});

describe('an Available host', () => {
  const available = (over: Partial<Host>) => host({ phase: 'Available', power: 'on', ...over });

  it.each([
    ['of which nobody moved the server', { rescue: null }, 'runs its own system', '', 'Free for an install. It runs its own system until then'],
    ['that is off', { rescue: null, power: 'off' }, 'is off', '', 'Free for an install. It is off'],
    ['of which nobody knows whether it is on', { rescue: null, power: 'unknown' }, 'not in the rescue system', '', 'Free for an install. It does not wait in the rescue system'],
    ['that left the rescue system', { rescue: rescue({ state: 'NotThere' }) }, 'runs its own system', 'rescue-system', 'Free for an install. It runs its own system until then'],
    ['whose disks are empty', { rescue: null, disks: disks('Blank', { word: 'blank' }) }, 'not in the rescue system', '', 'Free for an install. It does not wait in the rescue system'],
    ['that is acquired through the rescue system', { rescue: null, lastOperation: acquiring() }, 'being acquired through the rescue system', '', 'It is being acquired through the rescue system now'],
    ['whose acquisition through the rescue system waits', { rescue: neverMoved({ before: 0 }), lastOperation: acquiring({ state: 'Pending', step: '' }) }, 'runs its own system', '', 'Free for an install. It runs its own system until then'],
    [
      'that is there and not ready',
      { rescue: rescue({ state: 'NotThere', runs: 'Rescue' }) },
      'in the rescue system, not ready',
      'rescue-system',
      'Free for an install. It does not wait in the rescue system, ready for one',
    ],
    [
      'that may be there',
      { rescue: rescue({ state: 'NotThere', runs: 'Unknown' }) },
      'may be in the rescue system',
      'rescue-system',
      'Free for an install. It does not wait in the rescue system, ready for one',
    ],
  ] as const)('%s says what the server does, and is not green', (_, over, want, place, help) => {
    expect(phaseWords(available(over))).toMatchObject({ text: want, place, tone: 'neutral' });
    expect(availableHelp(available(over))).toBe(help);
    expect(availableTone(available(over))).toBe('neutral');
  });

  it('is green where the server is ready, and says whom it is for', () => {
    const ready = available({ rescue: rescue(), disks: disks('Decided', { waits: false }) });
    expect(availableTone(ready)).toBeUndefined();
    expect(availableHelp(ready)).toBe('Ready for an install: it waits in the rescue system');
    expect(phaseWords(ready)).toMatchObject({ text: 'ready in the rescue system, not free for others', why: 'why it is Decided' });
    expect(text({ phase: 'Available', rescue: rescue(), disks: disks('Freed') })).toBe('ready in the rescue system');
    expect(availableTone(host({ phase: 'Pending' }))).toBeUndefined();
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
