// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { Account, AccountRescue, DiskDecision, Host, HostRescue, Operation } from '../api/types';
import { accounts, acquisitionSetting, historyEntry, hosts, looked, ONE_STEP, rescue } from '../test/fixtures';
import { describeEntry } from './archive';
import { decidedByRule, decisionLine, ruleElsewhere } from './decision';
import { pastDecision } from './diskAnswers';
import { busyProblem } from './power';
import { endsNewServer, endsOwnMove, isNewServerMove, movesNewServer, newServerComes, newServerWaits, selectionEndsNewServers, selectionEndsOwnMoves, takesNewServer, takesOwnMove } from './newServers';
import { notMoved } from './makeReady';
import { phaseWords, RESCUE_PLACE } from './phaseWords';
import { newServersText, rescueOf, takesNewServers } from './rescueSetting';
import { isOwnMove, isReturn } from './returns';
import { decidesAfterMove, decidesThen, readyToInstall, ruleHoldsOn } from './waiting';

const NOW = Date.parse('2026-12-12T10:00:00Z');
const op = (o: Partial<Operation> = {}): Operation => ({
  ...ONE_STEP, id: '7q2t9k3x1m5a8', action: 'acquire-rescue', state: 'Pending', message: '', requestedBy: 'meshi', reason: 'new server',
  requestedAt: '2026-12-12T09:52:00Z', startedAt: null, finishedAt: null, ...o,
});
const NOT_THERE = { state: 'NotThere', message: 'a new server: meshi moves it there by itself', runs: '', since: null, readyAt: null, by: '' } as const;

/** A new server before meshi asks for its move; with an operation, on its way. */
function host(o: Partial<Operation> | null = null, r: Partial<HostRescue> = {}, over: Partial<Host> = {}): Host {
  return {
    ...hosts()[0]!,
    phase: 'Pending',
    detailsUpdated: '2026-12-12T09:00:00Z',
    conditions: [{ type: 'InRescue', status: 'False', reason: 'NotThere', message: '', lastTransitionTime: null }],
    acquisition: { state: 'acquired', message: '', arrival: 'New', arrivalMessage: '' },
    disks: null,
    lastOperation: o && op(o),
    rescue: rescue(o ? { state: 'Moving', message: 'its move', by: 'meshi', ...r } : { ...NOT_THERE, ...r }),
    ...over,
  };
}
const comes = host();
const waits = host({}, { before: 0 });
const runs = host({ state: 'Running' });
const there = host({ state: 'Succeeded' }, { state: 'Ready' }, { phase: 'Available' });
const left = host(null, { message: 'a new server that meshi left to a person: why' }, { acquisition: { state: 'acquired', message: '', arrival: 'Before', arrivalMessage: 'why' } });

describe('a move that meshi asks for by itself', () => {
  it('is that of a new server by its reason, and no move back', () => {
    expect([op(), op({ reason: 'restarted' }), op({ requestedBy: 'user:anna', reason: '' }), op({ action: 'install' }), null].map((o) => [isNewServerMove(o), isReturn(o), isOwnMove(o)])).toEqual([
      [true, false, true],
      [false, true, true],
      [false, false, false],
      [false, false, false],
      [false, false, false],
    ]);
    // (one of a kind that a later meshi asks for is told like a person's)
    expect(isNewServerMove(op({ reason: 'something else' }))).toBe(false);
  });

  it('comes until it runs: what somebody does ends it so long', () => {
    expect([comes, waits, runs, there, left].map((h) => [newServerComes(h), newServerWaits(h), movesNewServer(h)])).toEqual([
      [true, false, false],
      [true, true, true],
      [false, false, true],
      [false, false, false],
      [false, false, false],
    ]);
  });

  it('is in the way of a look alone, and says so', () => {
    expect(busyProblem(waits)).toBe('It is a new server, and meshi moves it to the rescue system by itself: cancel that first, or wait for it');
    expect(busyProblem(waits, true)).toBeUndefined();
    expect(busyProblem(runs, true)).toBe('An operation is running on this host');
    expect(busyProblem(comes)).toBeUndefined();
  });
});

describe('what somebody ends of it', () => {
  const ends = 'It is a new server: meshi does not move it to the rescue system by itself then.';

  it('is said of all that uses the server, and of leaving it alone', () => {
    for (const action of ['power-on', 'power-off', 'power-off-hard', 'reboot', 'reset', 'hold', 'accept', 'set-rdns'] as const) {
      expect(endsNewServer(comes, action)).toBe(ends);
      expect(endsOwnMove(waits, action)).toBe(ends);
    }
    for (const doing of ['maintenance', 'login', 'archive'] as const) {
      expect(endsNewServer(comes, doing)).toBe(ends);
      for (const h of [there, left]) expect(endsNewServer(h, doing)).toBe('');
    }
    for (const action of ['refresh', 'inspect', 'acquire', 'release'] as const) expect(endsNewServer(comes, action)).toBe('');
    for (const h of [runs, there, left]) expect(endsNewServer(h, 'reboot')).toBe('');
  });

  it('is said of a move and of an install that take its place', () => {
    const first = 'It is a new server that meshi moves to the rescue system by itself.';
    expect(takesNewServer(comes, 'wait')).toBe(`${first} This takes the place of that, and you decide about its disks.`);
    expect(takesOwnMove(waits, 'back')).toBe(`${first} This takes the place of that: meshi does not move it there by itself then.`);
    expect(takesOwnMove(waits, 'install')).toBe(`${first} The install takes the place of that: meshi does not move it there by itself then.`);
    expect(takesNewServer(left, 'wait')).toBe('');
    // A server that restarted is told of as before.
    expect(takesOwnMove({ ...waits, acquisition: { state: 'acquired', message: '', arrival: '' }, lastOperation: op({ reason: 'restarted' }) }, 'back')).toMatch(/^It restarted while it waited/);
  });

  it('is counted for a selection', () => {
    expect(selectionEndsNewServers([left, there], 'reboot')).toBe('');
    expect(selectionEndsNewServers([comes], 'reboot')).toBe('It is a new server: meshi does not move it to the rescue system by itself then, and you decide.');
    expect(selectionEndsNewServers([comes, waits], 'hold')).toMatch(/^They are new servers: meshi does not move them /);
    expect(selectionEndsNewServers([comes, left, left], 'reboot')).toMatch(/^1 of them is a new server: meshi does not move it /);
    expect(selectionEndsNewServers([comes, waits, left], 'reboot')).toMatch(/^2 of them are new servers: /);
    expect(selectionEndsNewServers([comes, left], 'maintenance')).toMatch(/^1 of them is a new server: meshi does not move it /);
    // Withdrawn is only what was asked for.
    expect(selectionEndsNewServers([comes, waits], 'withdraw')).toMatch(/^1 of them is a new server: /);
    const back = { ...waits, acquisition: { state: 'acquired', message: '', arrival: '' } as const, lastOperation: op({ reason: 'restarted' }) };
    expect(selectionEndsOwnMoves([back, waits], 'withdraw')).toMatch(/^1 of them restarted while it waited there, .+ 1 of them is a new server: /);
  });
});

describe('the words beside the phase of a new server', () => {
  it('say that nobody has to do anything, before meshi logged in and after', () => {
    const waiting = { state: 'waiting', message: 'meshi has not logged in to the server yet', arrival: 'New', arrivalMessage: '' } as const;
    const words = { text: 'a new server: meshi makes it ready by itself', tone: 'info', why: NOT_THERE.message, place: '' };
    expect(phaseWords(host(null, {}, { acquisition: waiting }))).toEqual({ ...words, why: waiting.message });
    expect(phaseWords(comes)).toEqual(words);
  });

  it('say of one that is off whose turn it is: meshi switches none on', () => {
    const waiting = { state: 'waiting', message: 'a new server, and it is off', arrival: 'New', arrivalMessage: '' } as const;
    const words = { text: 'a new server, but off: switch it on at the ISP', tone: 'info', why: waiting.message, place: RESCUE_PLACE };
    expect(phaseWords(host(null, {}, { acquisition: waiting, power: 'off' }))).toEqual(words);
    expect(phaseWords(host(null, {}, { power: 'off' }))).toEqual({ ...words, why: NOT_THERE.message });
    expect(phaseWords(host({}, { before: 0 }, { power: 'off' }))?.text).toMatch(/^a new server, waits to move/);
    // Somebody may make it ready, also with others.
    const account = { ...accounts().find((a) => a.name === 'robot-main')!, acquisition: acquisitionSetting({ enabled: true }, { required: true, newServers: true }) };
    const may = { operate: true, update: true, writeAccount: true };
    expect(notMoved(comes, account, may, NOW)).toBe('It is a new server, and meshi moves it there by itself');
    expect(notMoved({ ...comes, power: 'off' }, account, may, NOW)).toBe('');
  });

  it('say its place, and that it moves', () => {
    expect(phaseWords(waits)?.text).toBe('a new server, waits to move to the rescue system: it is next');
    expect(phaseWords(runs)?.text).toBe('a new server, moving to the rescue system');
  });

  it('leave one that meshi leaves to a person as any other', () => {
    expect(phaseWords(left)).toMatchObject({ text: 'not in the rescue system', why: 'a new server that meshi left to a person: why' });
  });
});

describe("the decision of the account's rule", () => {
  const decision = { ...looked('old-system').answer.decision, way: 'erase', allow: 'listed', by: 'meshi', at: '2026-12-12T09:52:00Z', source: 'Policy', policy: 'newServers', expires: null } as DiskDecision;

  it('is told as what it is: nobody made it', () => {
    expect(decidedByRule(decision)).toBe(true);
    expect(decidedByRule({ source: 'Policy', policy: 'something else' })).toBe(false);
    expect(decidedByRule({ source: 'Person', policy: '' })).toBe(false);
    expect(decisionLine(decision, NOW)).toMatch(/^Decided by the account's rule for new servers: erase everything\. 12 Dec \d\d:52\.$/);
  });

  it('leaves the disks to nobody while the server waits, and to whoever moves it otherwise', () => {
    const disks = (reason: string) => ({ ...looked('old-system').summary, free: { status: 'True' as const, reason, message: '' } });
    for (const state of ['Ready', 'NoAnswer'] as const) expect(decidesThen({ disks: disks('Policy'), rescue: rescue({ state }) })).toBe('no');
    expect(decidesThen({ disks: disks('Policy'), rescue: rescue(NOT_THERE) })).toBe('yes');
    expect(decidesThen({ disks: disks('Freed'), rescue: rescue(NOT_THERE) })).toBe('no');
    const condition = { status: 'True' as const, reason: 'Policy', message: '' };
    // An install that somebody asks for goes by it only there, as the move back of one that restarted.
    expect([rescue(), rescue({ state: 'NoAnswer' }), rescue({ state: 'Moving' }), rescue(NOT_THERE), null].map((r) => ruleElsewhere(decision, { rescue: r }))).toEqual([false, false, true, true, true]);
    expect(ruleElsewhere({ source: 'Person' }, { rescue: rescue(NOT_THERE) })).toBe(false);
    expect(pastDecision({ decision, condition })).toBe("The account's rule for new servers says that they may be erased. That ends as soon as somebody moves the server");
    expect(pastDecision({ decision, condition }, true)).toBe("The account's rule for new servers says that they may be erased. That holds as long as the server waits in the rescue system");
  });
});

describe("the decision of the account's rule, where a person moves a server that waits", () => {
  // The move starts a fresh rescue system, and nobody knows what ran before it on a server that is off.
  const policy = { ...looked('old-system').summary, free: { status: 'True' as const, reason: 'Policy', message: '' } };
  const waiting = (state: 'Ready' | 'NoAnswer', power: Host['power']) => ({ disks: policy, rescue: rescue({ state }), power });

  it('holds on where the server is on, and ends where it is off', () => {
    for (const state of ['Ready', 'NoAnswer'] as const) {
      expect([ruleHoldsOn(waiting(state, 'on')), decidesAfterMove(waiting(state, 'on'))]).toEqual([true, 'no']);
      expect([ruleHoldsOn(waiting(state, 'unknown')), decidesAfterMove(waiting(state, 'unknown'))]).toEqual([true, 'no']);
      expect([ruleHoldsOn(waiting(state, 'off')), decidesAfterMove(waiting(state, 'off'))]).toEqual([false, 'yes']);
    }
    // Without a move it holds: the host is Available still.
    expect(readyToInstall(waiting('Ready', 'off'))).toBe(true);
  });

  it("is the rule's alone: what a person decided holds on", () => {
    const freed = { ...policy, free: { ...policy.free, reason: 'Freed' } };
    expect(decidesAfterMove({ ...waiting('Ready', 'off'), disks: freed })).toBe('no');
    expect(decidesAfterMove({ disks: policy, rescue: rescue(NOT_THERE), power: 'on' })).toBe('yes');
  });
});

describe("the account's setting for new servers", () => {
  const account = (r: Partial<AccountRescue>, over: Partial<Account> = {}): Account => ({
    ...accounts().find((a) => a.name === 'robot-main')!,
    acquisition: acquisitionSetting({ enabled: true }, r),
    ...over,
  });

  it('holds only where its servers wait in the rescue system, and for no older meshi', () => {
    expect(takesNewServers(account({ required: true, newServers: true }))).toBe(true);
    expect(takesNewServers(account({ required: true }))).toBe(false);
    expect(takesNewServers(account({ required: false, newServers: true }))).toBe(false);
    expect(takesNewServers(undefined)).toBe(false);
    const { newServers, newSince, newProblem, ...older } = acquisitionSetting({}, { required: true }).rescue!;
    expect([newServers, newSince, newProblem]).toEqual([false, null, '']);
    const a = account({}, { acquisition: { ...acquisitionSetting({ enabled: true }), rescue: older as AccountRescue } });
    expect(takesNewServers(a)).toBe(false);
    expect(rescueOf(a)).toMatchObject({ required: true, newServers: false, newProblem: '' });
  });

  it('says which servers are new, and why none is', () => {
    const on = { required: true, newServers: true };
    expect(newServersText(account({ ...on, newSince: '2026-12-10T09:00:00Z' }), NOW)).toMatch(/^meshi moves a new server there by itself: one that comes after 10 Dec \d\d:00\.$/);
    expect(newServersText(account(on))).toBe('meshi moves no new server there by itself yet: first it has to list the same servers twice, at least 10 minutes apart.');
    expect(newServersText(account(on, { hosts: 0 }))).toMatch(/apart\. The account has no server yet: the first ones wait for you\.$/);
    const newProblem = 'the account had more than 2000 servers, which is as many as meshi keeps in its list: it cannot tell a new one any more';
    expect(newServersText(account({ ...on, newProblem }))).toBe(`meshi moves no new server there by itself: ${newProblem}.`);
    expect(newServersText(account({ ...on, newSince: '2026-12-10T09:00:00Z' }, { paused: true }))).toBe('The account is paused: a server that comes meanwhile waits for you.');
    // The account says what keeps all of its servers from there.
    expect(newServersText(account({ ...on, newSince: '2026-12-10T09:00:00Z', problem: 'the account has no SSH key' }))).toBe('');
  });
});

it('is an entry of the history', () => {
  const message = 'a new server that meshi leaves to a person: its clock is more than 10 minutes off';
  expect(describeEntry(historyEntry({ time: '2026-12-12T09:50:00Z', type: 'NewServer', message }))).toEqual({ text: 'New server', detail: message, failed: false });
  const words = 'erase everything: one thing is lost, about 2 GB used';
  const said = (type: string, by: string, message = '') => describeEntry(historyEntry({ time: '2026-12-12T09:52:00Z', type, by, message }));
  expect(said('DisksDecided', 'meshi', words)).toEqual({ text: "Decided about its disks, by the account's rule for new servers: it may be erased", detail: words, failed: false });
  expect(said('DisksDecided', 'user:anna', words)).toEqual({ text: 'Decided about its disks by anna', detail: words, failed: false });
  expect(said('DisksDecisionRemoved', '')).toEqual({ text: 'The decision about its disks was taken back', detail: '', failed: false });
});
