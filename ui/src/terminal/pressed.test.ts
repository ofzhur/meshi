// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { afterEach, describe, expect, it, vi } from 'vitest';
import { forgetPress, press, pressedFor } from './pressed';

afterEach(() => vi.useRealTimers());

describe('the mark of the button Terminal', () => {
  it('names the host, for some seconds and for one page', () => {
    vi.useFakeTimers({ now: Date.UTC(2026, 11, 12, 10) });
    expect(pressedFor()).toBe('');
    press('default/worker-07');
    // The page may look twice before it is there.
    expect([pressedFor(), pressedFor()]).toEqual(['default/worker-07', 'default/worker-07']);
    vi.advanceTimersByTime(29_000);
    expect(pressedFor()).toBe('default/worker-07');
    vi.advanceTimersByTime(2_000);
    expect(pressedFor()).toBe('');
    press('default/worker-07');
    forgetPress();
    expect(pressedFor()).toBe('');
    expect(localStorage).toHaveLength(0);
  });

  it.each(['null', '"x"', '{}', '{"host":"a"}', '{"host":1,"at":1}', '{', `{"host":"a","at":${Date.now() + 3600_000}}`])('is none in %s', (stored) => {
    localStorage.setItem('meshi.terminal', stored);
    expect(pressedFor()).toBe('');
  });

  it('is none in a browser that keeps nothing', () => {
    const refuse = () => {
      throw new DOMException('denied', 'SecurityError');
    };
    for (const f of ['getItem', 'setItem', 'removeItem'] as const) vi.spyOn(Storage.prototype, f).mockImplementation(refuse);
    press('default/worker-07');
    expect(pressedFor()).toBe('');
    forgetPress();
    vi.restoreAllMocks();
  });
});
