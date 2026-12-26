// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { PAGE_CHANNEL, PAGE_KEY, PageValues } from './page';

/** The channel of the tabs of one address: every tab hears the others, not itself. */
class Channel {
  static tabs: Channel[] = [];
  onmessage: ((e: MessageEvent) => void) | null = null;
  readonly name: string;
  constructor(name: string) {
    this.name = name;
    Channel.tabs.push(this);
  }
  postMessage(data: unknown) {
    for (const c of [...Channel.tabs]) if (c !== this && c.name === this.name) c.onmessage?.({ data } as MessageEvent);
  }
  close() {
    Channel.tabs = Channel.tabs.filter((c) => c !== this);
  }
}

/** A tab with a storage of its own, which starts with value. */
function tab(value: string | null): PageValues {
  window.sessionStorage.clear();
  if (value) window.sessionStorage.setItem(PAGE_KEY, value);
  const p = new PageValues();
  p.open();
  window.sessionStorage.clear();
  return p;
}

describe('the page value of a tab', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    Channel.tabs = [];
    vi.stubGlobal('BroadcastChannel', Channel);
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it('keeps a session value over a reload, and a sign-in step for the next step only', () => {
    const p = tab(null);
    p.keep('/auth/login/password', 'step-1', { next: 'mfa' });
    expect(p.valueFor('/auth/login/mfa')).toBe('step-1');
    expect(p.valueFor('/hosts')).toBeNull();
    expect(window.sessionStorage.getItem(PAGE_KEY)).toBeNull();
    // The secret of an enrolment has no "next".
    p.keep('/auth/login/mfa-enrollment', 'step-2', { secret: 's' });
    expect(p.valueFor('/auth/login/mfa-enrollment/confirm')).toBe('step-2');

    p.keep('/auth/login/mfa', 'session-1', { next: 'done' });
    expect(p.valueFor('/hosts')).toBe('session-1');
    expect(p.valueFor('/auth/login/password')).toBeNull();
    expect(new PageValues().valueFor('/hosts')).toBe('session-1');
    // A password change makes the session anew.
    p.keep('/session/password', 'session-2', undefined);
    expect(new PageValues().valueFor('/hosts')).toBe('session-2');

    p.forget();
    expect(p.has()).toBe(false);
    expect(window.sessionStorage.getItem(PAGE_KEY)).toBeNull();
  });

  it('gets the value of a new tab from one that has it', async () => {
    tab('session-1');
    const fresh = tab(null);
    await expect(fresh.another('/session', null)).resolves.toBe('session-1');
    expect(fresh.valueFor('/hosts')).toBe('session-1');
    expect(window.sessionStorage.getItem(PAGE_KEY)).toBe('session-1');
  });

  it('says so soon when no tab has it, and asks no second time at once', async () => {
    const fresh = tab(null);
    const asked = fresh.another('/session', null);
    await vi.advanceTimersByTimeAsync(500);
    await expect(asked).resolves.toBeNull();
    const heard = vi.fn();
    const other = new Channel(PAGE_CHANNEL);
    other.onmessage = heard;
    await expect(fresh.another('/hosts', null)).resolves.toBeNull();
    expect(heard).not.toHaveBeenCalled();
    // Later it asks again.
    await vi.advanceTimersByTimeAsync(5_000);
    const later = fresh.another('/hosts', null);
    expect(heard).toHaveBeenCalledOnce();
    await vi.advanceTimersByTimeAsync(500);
    await expect(later).resolves.toBeNull();
  });

  it('gives every tab the value of a new session, and never takes a refused one again', async () => {
    const asleep = tab('session-1');
    const a = tab('session-1');
    const b = tab(null);
    // The tab that sleeps hears nothing, and offers its old value later.
    Channel.tabs[0]!.onmessage = null;
    b.keep('/auth/login/password', 'session-2', { next: 'done' });
    expect(a.valueFor('/hosts')).toBe('session-2');
    expect(asleep.valueFor('/hosts')).toBe('session-1');

    const c = tab('session-1');
    Channel.tabs[0]!.onmessage = null;
    await expect(c.another('/hosts', 'session-1')).resolves.toBe('session-2');
    Channel.tabs = Channel.tabs.filter((_, i) => i === 3);
    const old = new Channel(PAGE_CHANNEL);
    old.onmessage = () => old.postMessage({ type: 'known', value: 'session-1' });
    const again = c.another('/hosts', 'session-2');
    await vi.advanceTimersByTimeAsync(500);
    await expect(again).resolves.toBeNull();
    expect(c.has()).toBe(false);
  });

  it('gives no step of a sign-in to another tab', async () => {
    const a = tab(null);
    a.keep('/auth/login/password', 'step-1', { next: 'mfa' });
    const b = tab(null);
    const asked = b.another('/session', null);
    await vi.advanceTimersByTimeAsync(500);
    await expect(asked).resolves.toBeNull();
    await expect(b.another('/auth/login/mfa', null)).resolves.toBeNull();
  });

  it('works alone without BroadcastChannel', async () => {
    vi.stubGlobal('BroadcastChannel', undefined);
    const p = tab('session-1');
    expect(p.valueFor('/hosts')).toBe('session-1');
    await expect(p.another('/hosts', 'session-1')).resolves.toBeNull();
  });
});
