// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { ApiClient } from '../api/client';
import { ApiError } from '../api/client';
import type { Account, AccountRescue, HostDetail, Operation } from '../api/types';
import { accounts, acquisitionSetting, hold, hosts, looked, ONE_STEP, rescue } from '../test/fixtures';
import { filtersFromParams } from './hostFilters';
import {
  askForMoves,
  fasterWithOneSync,
  hostNotes,
  makeReadyPath,
  moveWaits,
  movesNow,
  notMoved,
  outcomeNow,
  pendingThenText,
  queueText,
  type Move,
  type MoveOutcome,
} from './makeReady';
import { whyNotThere } from './waiting';

const NOW_TEXT = '2026-12-20T12:00:00Z';
const NOW = Date.parse(NOW_TEXT);
const worker: HostDetail = hosts()[0]!;
const robot: Account = accounts().find((a) => a.name === 'robot-main')!;
const consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'md-0-abc' };

const op = (o: Partial<Operation> = {}): Operation => ({
  ...ONE_STEP,
  id: '3k9x1m5q7a2t9',
  action: 'acquire-rescue',
  state: 'Pending',
  message: '',
  requestedBy: 'user:anna',
  requestedAt: '2026-12-20T11:58:00Z',
  startedAt: null,
  finishedAt: null,
  ...o,
});

// A day names its year once another year began.
beforeEach(() => void vi.useFakeTimers({ toFake: ['Date'], now: new Date('2026-12-20T12:00:00Z') }));
afterEach(() => void vi.useRealTimers());

describe('which servers of a selection can be moved to the rescue system', () => {
  const may = { operate: true, update: true, writeAccount: true };
  const keeps = keeping();
  const keptOnce = (reason: string) => ({
    ...looked('data').summary,
    way: 'keep' as const,
    by: 'user:anna',
    decidedAt: '2026-12-17T09:00:00Z',
    free: { status: 'False' as const, reason, message: 'it is so' },
  });
  it.each<[string, Partial<HostDetail>, RegExp | string]>([
    ['one that runs its own system', {}, ''],
    ['one that is off', { power: 'off' }, ''],
    ['one that does not answer there', { rescue: rescue({ state: 'NoAnswer' }) }, ''],
    ['one that left the rescue system', { rescue: rescue({ state: 'NotThere', runs: 'Leaving' }) }, ''],
    ['one whose last move failed', { lastOperation: op({ state: 'Failed' }) }, ''],
    ['an archived host', { phase: 'Archived' }, 'It is archived'],
    ['a claimed one', { phase: 'Claimed', consumer }, /^Never on a claimed host/],
    ['a claimed one that its account does not list', { phase: 'Missing', consumer }, /^Never on a claimed host/],
    ['one that somebody left alone', { phase: 'Held', hold: hold() }, /^bob left worker-07 alone on 17 Dec: it is in use\. Release it first$/],
    ['one that is held after an install', { phase: 'Held', hold: hold({ reason: 'Install' }) }, /Release it, or make it ready on its own page$/],
    ['one that its account does not list', { phase: 'Missing' }, /does not list the server/],
    ['one without an IPv4 address', { ipv4: '' }, /no IPv4 address/],
    ['one that waits there', { rescue: rescue() }, 'It waits there already'],
    ['one that is on its way', { rescue: rescue({ state: 'Moving' }) }, 'It is on its way there already'],
    ['one that waits for its turn', { rescue: rescue({ state: 'Moving', before: 3 }) }, 'It waits for its turn to move there already: 3 moves are before it'],
    ['one that restarted, and whose move back by meshi waits', { rescue: rescue({ state: 'Moving', before: 3 }), lastOperation: op({ requestedBy: 'meshi' }) }, ''],
    ['one that meshi moves back now', { rescue: rescue({ state: 'Moving' }), lastOperation: op({ requestedBy: 'meshi', state: 'Running' }) }, 'It is on its way there already'],
    ['a new one that meshi moves by itself', { acquisition: { ...worker.acquisition, arrival: 'New' } }, 'It is a new server, and meshi moves it there by itself'],
    ['a new one whose move waits', { acquisition: { ...worker.acquisition, arrival: 'New' }, rescue: rescue({ state: 'Moving', before: 3 }), lastOperation: op({ requestedBy: 'meshi', reason: 'new server' }) }, 'It is a new server, and meshi moves it there by itself'],
    ['a new one that meshi left to a person', { acquisition: { ...worker.acquisition, arrival: 'Before', arrivalMessage: 'its clock is off' } }, ''],
    ['one whose data is to be kept', { disks: keeps }, ''],
    ['one whose data is to be kept, and that is off', { disks: keeps, power: 'off' }, ''],
    [
      'one whose data is to be kept, and of which nobody knows whether it is on',
      { disks: keeps, power: 'unknown' },
      'Its data is to be kept, and the ISP does not say whether it is on: only a reset would move it, and none is allowed for it here. Make it ready on its own page',
    ],
    ['one whose data is to be kept, and that waits there', { disks: keeps, rescue: rescue() }, 'It waits there already'],
    [
      'one whose data is to be kept, and that was reset for its move there',
      { disks: keeps, rescue: rescue({ clean: false }) },
      'It waits there already. No install there keeps its data: its own page says what to do',
    ],
    ['one whose data was to be kept, until its disks changed', { disks: keptOnce('Changed') }, /^anna decided on 17 Dec: keep the data, .+ \(it is so\): decide about its disks on its own page$/],
    ['one whose data was to be kept, for 30 days', { disks: keptOnce('RunOut') }, /^anna decided on 17 Dec: keep the data, /],
    ['one that may be erased, until its disks changed', { disks: { ...keptOnce('Changed'), way: 'erase' } }, ''],
    ['one with something else under way', { lastOperation: op({ action: 'inspect', state: 'Running' }) }, 'An operation is running on this host'],
  ])('%s', (_, host, want) => {
    const got = notMoved({ ...worker, ...host }, robot, may, NOW);
    if (want === '') expect(got).toBe('');
    else expect(got).toMatch(want);
    // The dialog ends the sentence.
    expect(got).not.toMatch(/\.$/);
  });

  it('says of the account what stops it', () => {
    expect(notMoved(worker, { ...robot, paused: true }, may)).toBe('Its account is paused: no move starts there');
    expect(notMoved(worker, { ...robot, inspection: null }, may)).toMatch(/no SSH key/);
    // Not while nobody knows the account.
    expect(notMoved(worker, undefined, may)).toBe('');
  });

  it('says of an account with too many servers that none is moved, whatever its sync interval is', () => {
    const large = { ...robot, hosts: 180, acquisition: acquisitionSetting({}, { movesAnHour: 0, syncRequestsAnHour: 182 }) };
    expect(notMoved(worker, large, may)).toBe(
      'meshi cannot move servers of its account: Robot allows 200 requests an hour, and each time that meshi lists its 180 servers takes 182 of them',
    );
    // A longer interval helps this one: its moves wait until then.
    expect(notMoved(worker, { ...large, hosts: 48 }, may)).toBe('');
  });

  it('says of one that waits there who is to do what, where its account wants its disks free', () => {
    const waits = { ...worker, rescue: rescue(), disks: { ...looked('data').summary, free: { status: 'False' as const, reason: 'Undecided', message: '' } } };
    expect(notMoved(waits, robot, may)).toBe('It waits there already');
    expect(notMoved({ ...waits, conditions: [required] }, robot, may)).toBe('It waits there already. Somebody is to decide about its disks, on its own page');
  });

  it('says which right is missing, before anything else', () => {
    const claimed = { ...worker, phase: 'Claimed' as const, consumer };
    expect(notMoved(claimed, robot, { ...may, operate: false })).toBe('You may not move it: that needs hosts.operate');
    expect(notMoved(claimed, robot, { ...may, update: false })).toBe('You may not move it: that needs hosts.update');
    expect(notMoved(claimed, robot, { ...may, operate: false, update: false })).toBe('You may not move it: that needs hosts.operate and hosts.update');
  });

  it("moves one again that lets the account's old key in, though it is ready there", () => {
    const old = { ...robot, acquisition: acquisitionSetting({}, { openToOldKey: [worker.name] }) };
    expect(notMoved({ ...worker, rescue: rescue() }, old, may)).toBe('');
  });
});

const required = { type: 'InRescue', status: 'False' as const, reason: 'NotThere', message: '', lastTransitionTime: '2026-12-20T11:58:00Z' };

/** The disks of a host whose data somebody decided to keep, in this way, and what the condition says of it. */
function keeping(message = 'its data is to be kept: it can be installed, not claimed', way: 'keep' | 'items' = 'keep') {
  return { ...looked('data').summary, way, free: { status: 'False' as const, reason: 'KeepsData', message } };
}

describe('what to know of a host before its server restarts', () => {
  it('says of one whose data is to be kept that it is not reset, and whether an install can start there then', () => {
    const notReset = 'It is not reset, whatever is allowed for the others: after a reset no install that keeps its data could start there';
    const there = 'Its data is to be kept: an install can start there after the move';
    const disks = keeping();
    expect(hostNotes({ ...worker, disks })).toEqual([`${there}, if the server shuts down for it`, notReset]);
    // What shuts down of a server that was there before counts only where meshi knows that system.
    const known = 'if meshi finds its old system by the host key, and that shuts down for it';
    for (const r of [{ runs: 'Unknown' }, { runs: 'Leaving' }, { message: 'it restarted: its own system runs again' }]) {
      const host = { ...worker, conditions: [required], disks, rescue: rescue({ state: 'NotThere', clean: null, ...r }) };
      expect(hostNotes(host)).toEqual([`${there}, ${known}`, notReset]);
    }
    expect(hostNotes({ ...worker, conditions: [required], disks, rescue: rescue({ state: 'NoAnswer' }) })).toEqual([
      expect.stringMatching(new RegExp(`^Its data is to be kept\\. Nothing answers in the rescue system now: .+ if that system is found again, or ${known}\\. .+[^.]$`)),
      notReset,
    ]);
    // One in the rescue system that is to be made ready there again has nothing to shut down.
    expect(hostNotes({ ...worker, disks, rescue: rescue() })).toEqual([there]);
    const unready = 'its data is to be kept, and an install cannot start in the rescue system: ';
    const left = rescue({ state: 'NotThere', runs: 'Rescue' });
    expect(hostNotes({ ...worker, disks: keeping(unready + whyNotThere({ rescue: left })), rescue: left })).toEqual([there]);
    // What an install left half-written comes up from no disks, however its old system ended.
    const half = `${unready}an earlier install may have left its disks half-written: switch it off, then install again`;
    expect(hostNotes({ ...worker, disks: keeping(half), rescue: rescue() })).toEqual([half.replace(/^i/, 'I')]);
    // A volume may stay on a disk that is erased otherwise: that install starts from anywhere.
    expect(hostNotes({ ...worker, disks: keeping(undefined, 'items') })).toEqual([
      'Some of its data is to be kept',
      'It is not reset, whatever is allowed for the others: what it has not written yet would be lost',
    ]);
  });

  it('says of one whose data is to be kept, and whose old system nobody sees shut down, what comes before the install', () => {
    // Also where it went off as it waited, and the rescue system with it.
    expect(hostNotes({ ...worker, disks: keeping(), power: 'off', rescue: rescue({ state: 'NoAnswer', clean: true }) })).toEqual([
      expect.stringMatching(/^Its data is to be kept\. The server is off, /),
    ]);
    const off = hostNotes({ ...worker, disks: keeping(), power: 'off' });
    expect(off).toEqual([expect.stringMatching(/^Its data is to be kept\. It can be installed as it is, .+ The server is off, .+, until the server has run from its disks once more$/)]);
    const cut = rescue({ clean: false, state: 'NotThere', runs: 'Rescue' });
    const message = `its data is to be kept, and an install cannot start in the rescue system: ${whyNotThere({ rescue: cut })}`;
    expect(hostNotes({ ...worker, conditions: [required], disks: keeping(message), rescue: cut })).toEqual([
      expect.stringMatching(/^Its data is to be kept, and an install cannot start in the rescue system: its old system was not shut down cleanly, .+[^.]$/),
      'Its host stays Pending until then',
    ]);
  });

  it('says what the hosts page says beside its phase', () => {
    expect(hostNotes(worker)).toEqual([]);
    const before = { ...worker, phase: 'Pending' as const, detailsUpdated: NOW_TEXT, acquisition: { ...worker.acquisition, state: 'waiting' as const, arrival: 'Before' as const }, hardware: null };
    expect(hostNotes(before)).toEqual(['It was there before meshi, and nobody has looked at it']);
    expect(hostNotes({ ...worker, moveFailed: 'the server did not go off, and runs on.', maintenance: true })).toEqual([
      'Its last move there failed: the server did not go off, and runs on',
      'It is in maintenance',
    ]);
    expect(hostNotes({ ...worker, lastOperation: op({ requestedBy: 'meshi' }) })).toEqual([
      'It restarted while it waited there. This takes the place of the move back that meshi asked for by itself',
    ]);
    expect(hostNotes({ ...worker, lastOperation: op({ requestedBy: 'meshi', state: 'Failed' }) })).toEqual([]);
  });

  it('says how many hosts stay Pending until somebody decides about their disks', () => {
    expect(pendingThenText(0, 0)).toBe('');
    expect(pendingThenText(1, 0)).toBe('1 host stays Pending in the rescue system until somebody decides about its disks, on its own page.');
    expect(pendingThenText(12, 0)).toBe('12 hosts stay Pending in the rescue system until somebody decides about the disks of each, on its own page.');
    expect(pendingThenText(0, 1)).toBe('1 host stays Pending in the rescue system until somebody decides about its disks, on its own page, unless its disks are empty.');
    expect(pendingThenText(0, 3)).toBe('3 hosts stay Pending in the rescue system until somebody decides about the disks of each, on its own page, unless the disks are empty.');
    expect(pendingThenText(2, 1)).toBe(
      '2 hosts stay Pending in the rescue system until somebody decides about the disks of each, on its own page. So does 1 that nobody has looked at, unless the disks are empty.',
    );
    expect(pendingThenText(2, 5)).toMatch(/ So do 5 that nobody has looked at, unless the disks are empty\.$/);
  });
});

describe('the queue', () => {
  const account = (r: Partial<AccountRescue> = {}, a: Partial<Account> = {}): Account => ({ ...robot, hosts: 40, ...a, acquisition: acquisitionSetting({}, r) });
  const LIMIT = 'At most 13 moves an hour: Robot allows 200 requests an hour, and listing 40 servers takes 41 of them.';

  it('says how many moves an hour there are, and about when the last begins', () => {
    const robotLimit = account({ movesAnHour: 13, syncRequestsAnHour: 41 });
    const three = 'meshi moves at most 3 servers of an account at a time, and each takes some minutes.';
    expect(queueText(robotLimit, 1, 0)).toBe(`${three} ${LIMIT}`);
    expect(queueText(robotLimit, 13, 0)).toBe(`${three} ${LIMIT}`);
    expect(queueText(robotLimit, 14, 0)).toBe(`${three} ${LIMIT} The last of them starts in about 1 hour, if no other move began in the last hour.`);
    expect(queueText(robotLimit, 40, 0)).toMatch(/starts in about 3 hours, if/);
    expect(queueText(robotLimit, 10, 4)).toBe(
      `${three} ${LIMIT} 4 moves of the account are before them. The last of them starts in about 1 hour, if no other move began in the last hour.`,
    );
  });

  it('names no hours where the ISP sets no limit', () => {
    const cloud = account({ movesAnHour: null });
    expect(queueText(cloud, 3, 0)).not.toMatch(/hour|times/);
    expect(queueText(cloud, 1, 1)).toMatch(/ 1 move of the account is before it\.$/);
    expect(queueText(cloud, 10, 0)).toMatch(/ All of them take about 4 times as long as one\.$/);
  });

  it('says that none starts, and what helps', () => {
    const none = account({ movesAnHour: 0, syncRequestsAnHour: 198 });
    expect(queueText(none, 5, 0)).toMatch(/^No move starts: .+ Set a longer sync interval\. Until then the moves wait\.$/);
    expect(queueText(none, 1, 2)).toMatch(/Until then its move waits\. 2 moves of the account are before it\.$/);
  });

  it('waits for nothing where no interval leaves room for a move', () => {
    const large = account({ movesAnHour: 0, syncRequestsAnHour: 181 }, { hosts: 180 });
    expect(queueText(large, 5, 0)).toMatch(/^No move starts: .+ No sync interval leaves room for one\.$/);
  });

  it('knows where a sync interval of an hour gives more moves', () => {
    // The table of docs/accounts.md: every 15 minutes 1, every 30 minutes 3, once an hour 5.
    const quarter = account({ movesAnHour: 1, syncRequestsAnHour: 164 });
    expect(fasterWithOneSync(quarter, 40, 0)).toBe(5);
    expect(fasterWithOneSync(account({ movesAnHour: 3, syncRequestsAnHour: 82 }), 40, 0)).toBe(5);
    expect(fasterWithOneSync(account({ movesAnHour: 0, syncRequestsAnHour: 196 }, { hosts: 48 }), 1, 0)).toBe(5);
    // it is once an hour already, or it helps nobody who waits for less than two
    expect(fasterWithOneSync(account({ movesAnHour: 5, syncRequestsAnHour: 41 }), 40, 0)).toBe(0);
    expect(fasterWithOneSync(quarter, 2, 0)).toBe(0);
    expect(fasterWithOneSync(quarter, 2, 1)).toBe(5);
    // nothing helps these
    expect(fasterWithOneSync(account({ movesAnHour: 0, syncRequestsAnHour: 181 }, { hosts: 180 }), 40, 0)).toBe(0);
    expect(fasterWithOneSync(account({ movesAnHour: null }), 40, 0)).toBe(0);
  });

  it('counts the moves of the account that come before new ones', () => {
    const all = [
      { ...worker, name: 'a', lastOperation: op() },
      { ...worker, name: 'b', lastOperation: op({ state: 'Running' }) },
      { ...worker, name: 'c', lastOperation: op({ state: 'Succeeded' }) },
      { ...worker, name: 'd', lastOperation: op({ action: 'refresh' }) },
      { ...worker, name: 'e', account: 'other', lastOperation: op() },
      { ...worker, name: 'f', namespace: 'lab', lastOperation: op() },
      { ...worker, name: 'g' },
      // Of those that meshi asked for by itself only the one that runs.
      { ...worker, name: 'h', lastOperation: op({ requestedBy: 'meshi' }) },
      { ...worker, name: 'i', lastOperation: op({ requestedBy: 'meshi', state: 'Running' }) },
    ];
    expect(movesNow(all, robot)).toBe(3);
    expect(all.filter(moveWaits).map((h) => h.name)).toEqual(['a', 'e', 'f', 'h']);
  });
});

describe('asking for the moves', () => {
  const named = (name: string) => ({ ...worker, name });
  const decision = { way: 'erase' as const, allow: 'listed' as const, volumes: [], hash: 'f'.repeat(64), resourceVersion: '7', free: false };
  const move = (name: string, m: Partial<Move> = {}): Move => ({ host: named(name), decision: null, params: { then: 'wait' }, ...m });
  const refused = (status: number, message: string) => new ApiError(status, status === 0 ? 'network' : 'conflict', message);

  /** What was sent, in its order, and the last outcome of each host. */
  async function ask(moves: Move[], fails: Record<string, Error> = {}, stopped: (sent: string[]) => boolean = () => false) {
    const sent: string[] = [];
    const outcomes: Record<string, MoveOutcome> = {};
    const answer = <T,>(what: string, value: T): Promise<T> => {
      sent.push(what);
      const err = fails[what];
      return err ? Promise.reject(err) : Promise.resolve(value);
    };
    const api = {
      saveDiskDecision: vi.fn((_: string, name: string) => answer(`decide ${name}`, {} as Awaited<ReturnType<ApiClient['saveDiskDecision']>>)),
      hostAction: vi.fn((_: string, name: string) => answer(`move ${name}`, { operation: op({ id: `op-${name}` }), warnings: [] })),
    };
    await askForMoves(api, moves, {
      onOutcome: (h, outcome) => void (outcomes[h.name] = outcome),
      stopped: () => stopped(sent),
    });
    return { sent, outcomes, api };
  }

  it("sends the decision first and then the move, each with its own host's name", async () => {
    const { sent, outcomes, api } = await ask([move('a', { decision, params: { then: 'wait', hard: 'true' } }), move('b')]);
    expect(sent.filter((s) => s.endsWith(' a'))).toEqual(['decide a', 'move a']);
    expect(sent.filter((s) => s.endsWith(' b'))).toEqual(['move b']);
    expect(api.saveDiskDecision).toHaveBeenCalledWith('default', 'a', { ...decision, confirm: 'a' });
    expect(api.hostAction).toHaveBeenCalledWith('default', 'a', { action: 'acquire-rescue', confirm: 'a', params: { then: 'wait', hard: 'true' } });
    expect(api.hostAction).toHaveBeenCalledWith('default', 'b', { action: 'acquire-rescue', confirm: 'b', params: { then: 'wait' } });
    expect(outcomes).toMatchObject({ a: { state: 'asked', operation: { id: 'op-a' } }, b: { state: 'asked', operation: { id: 'op-b' } } });
  });

  it('moves no server whose decision was refused, asks for nothing twice, and goes on with the others', async () => {
    const { sent, outcomes } = await ask([move('a', { decision }), move('b', { decision }), move('c')], {
      'decide a': refused(409, 'somebody looked at the disks of a meanwhile'),
      'move b': refused(409, 'b has an inspect request that is not done yet'),
    });
    expect([...sent].sort()).toEqual(['decide a', 'decide b', 'move b', 'move c']);
    expect(outcomes.a).toEqual({ state: 'refused', why: 'It was refused: somebody looked at the disks of a meanwhile. Nothing was changed.', decided: false, unsure: '' });
    expect(outcomes.b).toEqual({
      state: 'refused',
      why: 'It was refused: b has an inspect request that is not done yet. What you decided about its disks is saved, and holds.',
      decided: true,
      unsure: '',
    });
    expect(outcomes.c).toMatchObject({ state: 'asked' });
  });

  it('does not say that nothing happened where nobody knows', async () => {
    const { sent, outcomes } = await ask([move('a'), move('b', { decision }), move('c', { decision })], {
      'move a': refused(502, 'bad gateway'),
      'move b': refused(504, 'gateway time-out'),
      'decide c': refused(502, 'bad gateway'),
    });
    expect(outcomes.a).toEqual({
      state: 'refused',
      why: 'No good answer came: bad gateway. The server may move all the same. Look at the host before you ask again.',
      decided: false,
      unsure: 'move',
    });
    expect(outcomes.b).toMatchObject({
      why: 'No good answer came: gateway time-out. What you decided about its disks is saved, and holds. The server may move all the same. Look at the host before you ask again.',
      decided: true,
      unsure: 'move',
    });
    // Nobody asked for this one's move.
    expect(outcomes.c).toMatchObject({
      why: 'No good answer came: bad gateway. It may be saved all the same. The server was not asked to move. Look at the host before you ask again.',
      unsure: 'decision',
    });
    expect(sent).not.toContain('move c');
  });

  it("finds a move whose answer was lost in what its host says, where the person's own request came since", () => {
    const lost: MoveOutcome = { state: 'refused', why: '', decided: false, unsure: 'move' };
    const before = { ...worker, lastOperation: op({ id: 'before', state: 'Failed' }) };
    const now = (o: Partial<Operation>) => ({ ...worker, lastOperation: op(o) });
    expect(outcomeNow(lost, before, now({ id: 'new' }), 'user:anna')).toEqual({ state: 'asked', operation: op({ id: 'new' }) });
    for (const other of [before, now({ id: 'new', requestedBy: 'user:bob' }), now({ id: 'new', action: 'reboot' }), { ...worker, lastOperation: null }]) {
      expect(outcomeNow(lost, before, other, 'user:anna')).toBe(lost);
    }
    // the API said no, or the move was never asked for
    for (const unsure of ['', 'decision'] as const) expect(outcomeNow({ ...lost, unsure }, before, now({ id: 'new' }), 'user:anna')).toEqual({ ...lost, unsure });
  });

  it.each([
    ['the API is out of reach', 0],
    ['the person is signed out', 401],
  ])('asks for no more once %s', async (_, status) => {
    const names = ['a', 'b', 'c', 'd', 'e', 'f'];
    const { sent, outcomes } = await ask(names.map((n) => move(n)), Object.fromEntries(names.map((n) => [`move ${n}`, refused(status, 'no')])));
    // Three at a time were under way.
    expect(sent).toEqual(['move a', 'move b', 'move c']);
    expect(names.map((n) => outcomes[n]?.state)).toEqual(['refused', 'refused', 'refused', 'notAsked', 'notAsked', 'notAsked']);
  });

  it('asks for no more once somebody stops it', async () => {
    const names = ['a', 'b', 'c', 'd', 'e'];
    const { sent, outcomes } = await ask(names.map((n) => move(n)), {}, (sent) => sent.length >= 3);
    expect(sent).toEqual(['move a', 'move b', 'move c']);
    expect(names.map((n) => outcomes[n]?.state)).toEqual(['asked', 'asked', 'asked', 'notAsked', 'notAsked']);
  });
});

describe('the way to the dialog', () => {
  it('selects the Pending hosts of an account whose servers do not wait there', () => {
    expect(makeReadyPath({ account: 'robot-main' })).toBe('/?account=robot-main&phase=Pending&rescue=NotThere,NoAnswer&dialog=make-ready');
    const path = makeReadyPath({ namespace: 'lab', account: 'robot-lab' });
    expect(path).toMatch(/^\/\?namespace=lab&account=robot-lab&/);
    expect(filtersFromParams(new URLSearchParams(path.slice(2)))).toEqual({ account: 'robot-lab', phase: ['Pending'], rescue: ['NotThere', 'NoAnswer'] });
  });
});
