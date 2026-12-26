// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { DisksSummary, HostInstall, HostRescue, Operation, PowerState } from '../api/types';
import { installEntry, NO_DECISION, ONE_STEP, rescue } from '../test/fixtures';
import { isWatched, resetAsk, resetForMany, restartWords, shutdownCancelSentence, shutdownEnd, shutdownSteps } from './shutdown';

const ADVICE = 'Shut it down yourself and try again, or allow the reset';
const UNWATCHED = ': meshi does not watch it any more, so whoever shuts it down now starts it as well, or tries again';

const host = (power: PowerState, r: Partial<HostRescue> | null = null, disks: DisksSummary | null = null, installs: HostInstall[] = []) => ({
  power, rescue: r && rescue(r), disks, installs,
});

const looked = (word: DisksSummary['word'], at: string): DisksSummary => ({ ...NO_DECISION, word, at, sentence: '', count: 2, size: 0, from: 'rescue', shape: '', reason: '' });

function op(over: Partial<Operation> = {}): Operation {
  return { ...ONE_STEP, id: 'a1', action: 'acquire-rescue', state: 'Failed', message: '', requestedBy: 'user:anna', requestedAt: null, startedAt: null, finishedAt: null, ...over };
}

describe('what the dialog asks before a server that runs may be reset', () => {
  it.each([
    ['one that runs', host('on'), false, 'may'],
    ['one that is off', host('off'), false, 'none'],
    ['one of which the ISP does not say whether it is on', host('unknown'), false, 'must'],
    ['one with nothing to lose', host('on'), true, 'none'],
    ['one with nothing to lose, power unknown', host('unknown'), true, 'none'],
    ['one that is ready in the rescue system', host('on', {}), false, 'none'],
    ['the same, power unknown', host('unknown', {}), false, 'none'],
    ['one that was left there, and is not ready', host('on', { state: 'NotThere', runs: 'Rescue' }), false, 'none'],
    ['one that does not answer there: its own system may run', host('on', { state: 'NoAnswer' }), false, 'may'],
    ['the same, power unknown', host('unknown', { state: 'NoAnswer' }), false, 'must'],
    ['one of which nobody knows which system it runs', host('on', { state: 'NotThere', runs: 'Unknown' }), false, 'may'],
    ['the same, power unknown', host('unknown', { state: 'NotThere', runs: 'Unknown' }), false, 'must'],
    ['the same, with nothing to lose', host('on', { state: 'NotThere', runs: 'Unknown' }), true, 'none'],
    ['the same, off', host('off', { state: 'NotThere', runs: 'Unknown' }), false, 'none'],
    ['one that was asked to start from its disks', host('on', { state: 'NotThere', runs: 'Leaving' }), false, 'may'],
    ['one that left the rescue system', host('on', { state: 'NotThere' }), false, 'may'],
  ] as const)('%s', (_, h, nothingToLose, want) => {
    expect(resetAsk(h, nothingToLose)).toBe(want);
  });
});

describe('what it says of the restart of one server among many', () => {
  const empty = looked('blank', '2026-12-17T10:00:00Z');
  it.each([
    ['one that runs', host('on'), false, false, 'it is shut down, and runs on if it does not go off'],
    ['the same, with the box ticked', host('on'), false, true, 'it is reset if it does not shut down within 5 minutes'],
    ['one with nothing to lose', host('on'), true, false, 'it is reset if it does not shut down within 5 minutes'],
    ['one with empty disks', host('on', null, empty), false, false, 'it is shut down, or reset at once if it answers nothing'],
    ['one that is off', host('off'), false, false, 'it is off: nothing to shut down'],
    ['one that waits there', host('on', {}), false, false, 'it runs a rescue system: it is reset into a fresh one'],
    ['one that does not answer there', host('on', { state: 'NoAnswer' }), false, false, 'it is shut down, and runs on if it does not go off'],
    ['one of which the ISP does not say whether it is on', host('unknown'), false, true, 'it is reset without a shutdown'],
    ['the same, with nothing to lose', host('unknown'), true, false, 'it is reset without a shutdown'],
  ] as const)('%s', (_, h, nothingToLose, allowed, want) => {
    expect(restartWords(h, nothingToLose, allowed)).toBe(want);
  });

  it('asks once for all that may be reset, and names those that need it', () => {
    expect(resetForMany('may', 12).label).toBe('Reset those of 12 that do not shut down within 5 minutes. What they have not written yet is lost.');
    expect(resetForMany('may', 1).label).toBe('Reset the one that does not shut down within 5 minutes. What it has not written yet is lost.');
    const must = resetForMany('must', 2, 'web-01 and web-02');
    expect(must.label).toBe('Reset 2 servers without a shutdown. What they have not written yet is lost.');
    expect(must.help).toMatch(/^The ISP does not say whether web-01 and web-02 are on, .+ Without this, they stay as they are, and are not counted\.$/);
    expect(resetForMany('must', 1, 'web-01').help).toMatch(/whether web-01 is on, .+ Without this, it stays as it is, and is not counted\.$/);
  });
});

describe('what the dialog says that happens to the server', () => {
  const text = (h: ReturnType<typeof host>, nothingToLose = false, back = false) => shutdownSteps(h, nothingToLose, back).join(' ');

  it('is a shutdown for one that runs', () => {
    expect(text(host('on'))).toBe(
      'Whatever runs on the server stops. meshi asks its system to shut down, and waits until the ISP says that the server is off. Then it starts it in the rescue system, and leaves it there.',
    );
    expect(text(host('on'), true, true)).toMatch(
      /and resets it back to its disks\. If it does not shut down within 5 minutes, meshi resets it, as everything on its disks may be erased\.$/,
    );
  });

  it('is a start for one that is off', () => {
    expect(text(host('off'))).toBe(
      'The server is off, so there is nothing to shut down. meshi starts it in the rescue system, and leaves it there. If somebody has switched it on meanwhile, meshi asks its system to shut down first.',
    );
    expect(text(host('off'), true, true)).toContain('and switches it off again at the end.');
  });

  it('is a reset at once where nobody could follow a shutdown', () => {
    expect(text(host('unknown'))).toBe('Whatever runs on the server stops. meshi resets it into the rescue system without a shutdown, and leaves it there.');
    expect(text(host('unknown'), true)).toMatch(/The ISP does not say whether this server is on\. meshi may reset it, as everything on its disks may be erased\.$/);
  });

  it('may be a reset at once where the disks were empty and nothing answers', () => {
    const at = new Date(Date.now() - 3 * 24 * 3600 * 1000).toISOString();
    const says = 'Its disks looked empty at the last look (3 days ago). If nothing answers there now, meshi resets it at once, without a shutdown.';
    expect(shutdownSteps(host('on', null, looked('blank', at)), false, false)).toEqual([expect.stringMatching(/asks its system to shut down/), says]);
    expect(text(host('on', { state: 'NoAnswer' }, looked('blank', at)))).toContain(says);
    for (const h of [host('on', null, looked('old-system', at)), host('off', null, looked('blank', at)), host('unknown', null, looked('blank', at)), host('on', {}, looked('blank', at))]) {
      expect(text(h)).not.toContain('looked empty');
    }
  });

  it('is a shutdown where an install started since the disks were empty, however that ended', () => {
    const empty = looked('blank', '2026-12-12T10:00:00Z');
    const installed = (startedAt: string | null, state: HostInstall['state'] = 'Succeeded') => installEntry({ startedAt, state });
    for (const since of [installed('2026-12-12T10:00:00Z'), installed('2026-12-12T11:00:00Z'), installed('2026-12-12T11:00:00Z', 'Failed')]) {
      expect(text(host('on', null, empty, [installed('2026-12-01T10:00:00Z'), since]))).not.toContain('looked empty');
    }
    expect(text(host('on', null, empty, [installed('2026-12-12T09:59:59Z'), installed(null)]))).toContain('Its disks looked empty');
  });

  it('is a fresh rescue system for one that waits there', () => {
    expect(text(host('on', {}), false, true)).toBe(
      'The server runs a rescue system, so there is nothing to shut down. meshi resets it into a fresh one, and resets it back to its disks.',
    );
    expect(text(host('on', { state: 'NoAnswer' }))).toMatch(/asks its system to shut down, .* Then it starts it in a fresh rescue system, and leaves it there\.$/);
  });

  it('is what holds for its own system where nobody knows which one runs, and says so first', () => {
    const says = 'Nobody knows which system runs there: it may be the rescue system, or its own. meshi takes it for its own, which may have something to lose.';
    const unknown = { state: 'NotThere', runs: 'Unknown' };
    expect(shutdownSteps(host('on', unknown), false, false)).toEqual([
      says,
      'Whatever runs on the server stops. meshi asks its system to shut down, and waits until the ISP says that the server is off. Then it starts it in a fresh rescue system, and leaves it there.',
    ]);
    expect(shutdownSteps(host('unknown', unknown), false, true)).toEqual([
      says,
      'Whatever runs on the server stops. meshi resets it into a fresh rescue system without a shutdown, and resets it back to its disks.',
    ]);
    // Of one that is off, nothing runs; and of these, somebody knows it, or asked for its own.
    for (const h of [host('off', unknown), host('on', { state: 'NotThere', runs: 'Leaving' }), host('on', { state: 'NotThere', runs: 'Rescue' })]) {
      expect(text(h)).not.toContain('Nobody knows');
    }
  });
});

describe('how it ended for a server that did not go off', () => {
  const asked = `worker-07 was asked to shut down, and still ran 15 minutes later. ${ADVICE}; cleanup: done`;
  it.each([
    ['it runs on', `${asked}; the server did not go off, and runs on${UNWATCHED}`, 'runs'],
    [
      'it runs on, and the ISP did not take the request',
      `worker-07 was asked to shut down, but the provider did not say that it took the request to shut down (hetzner-robot: the reset failed at Hetzner; try again or contact support (RESET_FAILED, HTTP 500)): it still ran 15 minutes later. ${ADVICE}; cleanup: done; the server did not go off, and runs on${UNWATCHED}`,
      'runs',
    ],
    ['it went off late', `${asked}; the server went off, and its own system runs again`, 'again'],
    ['it went off late, and is silent', `${asked}; the server was started from its disks, and does not answer yet`, 'quiet'],
    ['it is off', `${asked}; the server is off: switch it on, or try again`, 'off'],
    [
      'nobody knows',
      `worker-07 was asked to shut down, and answered nothing 15 minutes later, and the provider did not say whether it was off. ${ADVICE}; cleanup: done; the server may be off: look at it at its provider, and switch it on there if it is`,
      'unsure',
    ],
    [
      'the cleanup did not finish',
      `worker-07 was asked to shut down, and answered nothing 15 minutes later, and whether it was off is not known (reading the power failed: 503). ${ADVICE}; cleanup did not finish at boot-back (a step took too long): the server may still run the rescue system, be off, or be on although it was off; see troubleshooting`,
      'unsure',
    ],
    ['one that waited runs its own system', `worker-07 was asked to shut down, and still ran 15 minutes later. It may still go down. ${ADVICE}; cleanup: done; the server's own system runs`, 'runs'],
    ['one that waited still waits', `worker-07 was asked to shut down, and still ran 15 minutes later. It may still go down. ${ADVICE}; cleanup: done; the server still waits in the rescue system`, null],
    [
      'it was not asked',
      'the provider does not say whether worker-07 is on, so meshi cannot see whether its system shuts down: nothing was armed, and the server runs on. Allow the reset, which loses what that system has not written yet, or decide first that everything on its disks may be erased; cleanup: done',
      'refused',
    ],
    [
      'its provider restarts it',
      'the provider restarts worker-07 as it arms the rescue system, so its system cannot be shut down first: nothing was armed, and the server runs on. Allow the reset; cleanup: done',
      'refused',
    ],
    ['it answers nothing after the start', `${asked}; the server is on and answers nothing, and its own system may run there, so meshi does not reset it: look at it at its provider, and reset it there if nothing runs`, null],
    ['another failure', 'the rescue system did not come up within 15 minutes; cleanup: done', null],
    ['a cancel', 'cancelled: the request was removed while acquire-rescue ran; cleanup: done; the server went off, and its own system runs again', null],
  ])('%s', (_, message, want) => {
    expect(shutdownEnd(op({ message }))).toBe(want);
  });

  it('says so of a failed acquisition through the rescue system only', () => {
    const message = `${asked}; the server did not go off, and runs on${UNWATCHED}`;
    expect(shutdownEnd(op({ message, action: 'install' }))).toBeNull();
    expect(shutdownEnd(op({ message, state: 'Running' }))).toBeNull();
  });
});

describe('while it is under way', () => {
  const watching = 'the server was asked to shut down: meshi watches it until 14:32 UTC, and starts it again if it goes off';

  it('knows a cleanup that watches the server', () => {
    const running = { state: 'Running', step: 'boot-back', cleanup: true, progress: watching } as const;
    expect(isWatched(op(running))).toBe(true);
    expect(isWatched(op({ ...running, progress: 'starting the server from its disks' }))).toBe(false);
    expect(isWatched(op({ ...running, state: 'Failed', cleanup: false, progress: '' }))).toBe(false);
  });

  it('says what a cancel does not take back, in that step only', () => {
    const running = op({ state: 'Running', step: 'shut-down' });
    expect(shutdownCancelSentence(running, host('on'))).toMatch(/meshi watches it for up to 30 minutes after that, and starts it from its disks if it goes off\.$/);
    expect(shutdownCancelSentence(running, host('on', { state: 'NoAnswer' }))).toMatch(/if it goes off, it stays off\.$/);
    expect(shutdownCancelSentence(running, host('on', { state: 'NotThere', runs: 'Unknown' }))).toMatch(/if it goes off, it stays off\.$/);
    expect(shutdownCancelSentence(running, host('on', { state: 'NotThere', runs: 'Leaving' }))).toMatch(/starts it from its disks if it goes off\.$/);
    // In an account that requires the rescue system its state is Moving by then, and runs is what held before.
    expect(shutdownCancelSentence(running, host('on', { state: 'Moving', runs: 'Rescue' }))).toMatch(/if it goes off, it stays off\.$/);
    expect(shutdownCancelSentence(running, host('on', { state: 'Moving', runs: 'Unknown' }))).toMatch(/if it goes off, it stays off\.$/);
    expect(shutdownCancelSentence(running, host('on', { state: 'Moving', runs: '' }))).toMatch(/starts it from its disks if it goes off\.$/);
    expect(shutdownCancelSentence({ ...running, step: 'arm-rescue' }, host('on'))).toBe('');
    expect(shutdownCancelSentence({ ...running, cleanup: true }, host('on'))).toBe('');
    expect(shutdownCancelSentence({ ...running, action: 'install' }, host('on'))).toBe('');
  });
});
