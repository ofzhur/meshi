// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError } from '../api/client';
import {
  CHANNEL_NAME,
  createIdleWatcher,
  formatCountdown,
  idleLimitMs,
  openSessionChannel,
  warningMs,
  type IdleWatcherOptions,
  type SessionMessage,
} from './idle';

const MIN = 60_000;
const LIMIT = 15 * MIN;

/** A watcher whose API keeps the deadline in `api.deadline`; returns its spies. */
function watch(over: Partial<IdleWatcherOptions> = {}) {
  const api = { deadline: Date.now() + LIMIT };
  const warn = vi.fn<(until: number | null) => void>();
  const expired = vi.fn();
  const broadcast = vi.fn<(m: SessionMessage) => void>();
  const postActivity = vi.fn(() => {
    api.deadline = Date.now() + LIMIT;
    return Promise.resolve();
  });
  const readDeadline = vi.fn(() => Promise.resolve(api.deadline));
  const w = createIdleWatcher({ deadline: api.deadline, limit: LIMIT, postActivity, readDeadline, warn, expired, broadcast, ...over });
  return { w, api, warn, expired, broadcast, postActivity, readDeadline };
}

describe('the idle watcher', () => {
  beforeEach(() => {
    vi.useFakeTimers({ now: new Date('2026-12-01T10:00:00Z') });
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it('asks the API two minutes before the limit, then warns', async () => {
    const { w, api, warn, readDeadline } = watch();
    await vi.advanceTimersByTimeAsync(13 * MIN - 1000);
    expect(readDeadline).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1000);
    expect(readDeadline).toHaveBeenCalledTimes(1);
    expect(warn).toHaveBeenLastCalledWith(api.deadline);
    w.stop();
  });

  it('does not warn when the API says the person works in another tab', async () => {
    const { w, api, warn, readDeadline } = watch();
    await vi.advanceTimersByTimeAsync(10 * MIN);
    // Activity in a tab without a channel to this one.
    api.deadline = Date.now() + LIMIT;
    await vi.advanceTimersByTimeAsync(3 * MIN);
    expect(readDeadline).toHaveBeenCalledTimes(1);
    expect(warn).not.toHaveBeenCalled();
    // The next look comes two minutes before the new deadline.
    await vi.advanceTimersByTimeAsync(10 * MIN);
    expect(readDeadline).toHaveBeenCalledTimes(2);
    expect(warn).toHaveBeenLastCalledWith(api.deadline);
    w.stop();
  });

  it('posts activity at most every 30 seconds and tells the other tabs', async () => {
    const { w, postActivity, broadcast, readDeadline } = watch();
    w.input();
    w.input();
    await vi.advanceTimersByTimeAsync(29_000);
    w.input();
    expect(postActivity).toHaveBeenCalledTimes(1);
    expect(broadcast).toHaveBeenCalledWith({ type: 'activity', at: Date.parse('2026-12-01T10:00:00Z') });
    await vi.advanceTimersByTimeAsync(1000);
    w.input();
    expect(postActivity).toHaveBeenCalledTimes(2);
    // The deadline moved with the activity: no look at 13 minutes.
    await vi.advanceTimersByTimeAsync(13 * MIN - 30_000);
    expect(readDeadline).not.toHaveBeenCalled();
    w.stop();
  });

  it('takes no input as activity while the warning shows; "Stay signed in" does', async () => {
    const { w, warn, postActivity } = watch();
    await vi.advanceTimersByTimeAsync(13 * MIN);
    expect(warn).toHaveBeenLastCalledWith(expect.any(Number));
    w.input();
    expect(postActivity).not.toHaveBeenCalled();
    await w.stay();
    expect(postActivity).toHaveBeenCalledTimes(1);
    expect(warn).toHaveBeenLastCalledWith(null);
    w.stop();
  });

  it('hides the warning on activity in another tab', async () => {
    const { w, warn } = watch();
    await vi.advanceTimersByTimeAsync(13 * MIN);
    w.activityElsewhere(Date.now());
    expect(warn).toHaveBeenLastCalledWith(null);
    w.stop();
  });

  it('signs out at the deadline when the API does not answer', async () => {
    const readDeadline = vi.fn(() => Promise.reject(new TypeError('Failed to fetch')));
    const { w, warn, expired } = watch({ readDeadline });
    await vi.advanceTimersByTimeAsync(13 * MIN);
    expect(warn).toHaveBeenLastCalledWith(expect.any(Number));
    expect(expired).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(2 * MIN);
    expect(expired).toHaveBeenCalledTimes(1);
    w.stop();
  });

  it('leaves a 401 to the sign-in page', async () => {
    const readDeadline = vi.fn(() => Promise.reject(new ApiError(401, 'session_ended', 'x', { reason: 'idle' })));
    const { w, warn, expired } = watch({ readDeadline });
    await vi.advanceTimersByTimeAsync(20 * MIN);
    expect(warn).not.toHaveBeenCalled();
    expect(expired).not.toHaveBeenCalled();
    expect(readDeadline).toHaveBeenCalledTimes(1);
    w.stop();
  });

  it('waits for Retry-After while meshi cannot check sign-ins', async () => {
    const readDeadline = vi.fn(() => Promise.reject(new ApiError(503, 'auth_unavailable', 'x', { retryAfter: 20 })));
    const { w, expired } = watch({ readDeadline });
    await vi.advanceTimersByTimeAsync(13 * MIN);
    expect(readDeadline).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(20_000);
    expect(readDeadline).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(10 * MIN);
    expect(expired).not.toHaveBeenCalled();
    w.stop();
  });

  it('keeps asking while the API holds a session its clock calls over', async () => {
    const { w, api, readDeadline, expired } = watch();
    api.deadline = Date.now() + 30 * MIN; // the server's clock is behind
    await vi.advanceTimersByTimeAsync(LIMIT);
    expect(expired).not.toHaveBeenCalled();
    expect(readDeadline).toHaveBeenCalled();
    w.stop();
  });

  it('stops', async () => {
    const { w, readDeadline } = watch();
    w.stop();
    await vi.advanceTimersByTimeAsync(LIMIT);
    expect(readDeadline).not.toHaveBeenCalled();
  });
});

describe('idle helpers', () => {
  it('reads the limit of a session', () => {
    expect(idleLimitMs({ lastActivityAt: '2026-12-01T10:00:00Z', idleExpiresAt: '2026-12-01T10:15:00Z' })).toBe(LIMIT);
    expect(idleLimitMs({ lastActivityAt: 'x', idleExpiresAt: 'y' })).toBe(LIMIT);
  });

  it('warns at most two minutes ahead, half of a short limit', () => {
    expect(warningMs(LIMIT)).toBe(2 * MIN);
    expect(warningMs(MIN)).toBe(30_000);
  });

  it('counts down in minutes and seconds', () => {
    expect(formatCountdown(105_000)).toBe('1:45');
    expect(formatCountdown(59_001)).toBe('1:00');
    expect(formatCountdown(-5)).toBe('0:00');
  });
});

describe('the channel between tabs', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('is absent without BroadcastChannel', () => {
    vi.stubGlobal('BroadcastChannel', undefined);
    expect(openSessionChannel(() => {})).toBeNull();
  });

  it('passes on only messages it knows', () => {
    const made: FakeChannel[] = [];
    class FakeChannel {
      name: string;
      onmessage: ((e: MessageEvent) => void) | null = null;
      posted: unknown[] = [];
      closed = false;
      constructor(name: string) {
        this.name = name;
        made.push(this);
      }
      postMessage(m: unknown) {
        this.posted.push(m);
      }
      close() {
        this.closed = true;
      }
    }
    vi.stubGlobal('BroadcastChannel', FakeChannel);
    const got = vi.fn();
    const ch = openSessionChannel(got);
    expect(made[0]?.name).toBe(CHANNEL_NAME);
    const deliver = (data: unknown) => made[0]?.onmessage?.({ data } as MessageEvent);
    deliver({ type: 'activity', at: 5 });
    deliver({ type: 'signed-out' });
    deliver({ type: 'activity', at: 'soon' });
    deliver({ type: 'token', token: 'x' });
    deliver('signed-out');
    expect(got.mock.calls).toEqual([[{ type: 'activity', at: 5 }], [{ type: 'signed-out' }]]);
    ch?.post({ type: 'signed-out' });
    expect(made[0]?.posted).toEqual([{ type: 'signed-out' }]);
    ch?.close();
    expect(made[0]?.closed).toBe(true);
  });
});
