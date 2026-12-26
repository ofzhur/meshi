// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { afterEach, describe, expect, it, vi } from 'vitest';
import { copyText, inSight, limiter } from './util';

// jsdom is no secure context, as a page over plain HTTP, and has no
// execCommand: this one copies the field whose whole text is selected.
let copied: { text: string; dialog: string | undefined } | null = null;

function execCommand(command: string): boolean {
  const from = document.querySelector('textarea');
  if (command === 'copy' && from && from.selectionStart === 0 && from.selectionEnd === from.value.length) {
    copied = { text: from.value, dialog: from.closest('dialog')?.id };
  }
  return true;
}

describe('copying a text over plain HTTP', () => {
  afterEach(() => {
    copied = null;
    document.body.innerHTML = '';
  });

  it('copies from the topmost open dialog, as nothing behind it can be selected', async () => {
    Object.assign(document, { execCommand });
    document.body.innerHTML = '<button id="page"></button><dialog id="closed"></dialog><dialog open id="below"></dialog><dialog open id="top"></dialog>';
    document.getElementById('page')!.focus();
    await copyText('SHA256:example');
    expect(copied).toEqual({ text: 'SHA256:example', dialog: 'top' });
    // Nothing is left of it, and the focus is where it was.
    expect(document.querySelector('textarea')).toBeNull();
    expect(document.activeElement?.id).toBe('page');

    document.body.innerHTML = '<dialog id="closed"></dialog>';
    await copyText('203.0.113.7');
    expect(copied).toEqual({ text: '203.0.113.7', dialog: undefined });
  });
});

describe('what is in sight', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    document.body.innerHTML = '';
  });

  const at = (el: Element, top: number, bottom: number) => {
    el.getBoundingClientRect = () => ({ top, bottom }) as DOMRect;
  };

  it('is the whole height, in the dialog and on the screen', () => {
    document.body.innerHTML = '<dialog><p></p></dialog>';
    const [dialog, el] = [document.querySelector('dialog')!, document.querySelector('p')!];
    vi.stubGlobal('innerHeight', 800);
    at(dialog, 50, 700);
    for (const [top, bottom, whole] of [
      [50, 700, true],
      [49.5, 700.5, true],
      [40, 100, false],
      [650, 710, false],
    ] as const) {
      at(el, top, bottom);
      expect(inSight(el)).toBe(whole);
    }
    // A dialog that ends below the screen.
    at(dialog, 50, 900);
    at(el, 790, 850);
    expect(inSight(el)).toBe(false);
  });

  it('ends where a phone shows its keyboard', () => {
    document.body.innerHTML = '<p></p>';
    const el = document.querySelector('p')!;
    vi.stubGlobal('innerHeight', 800);
    at(el, 500, 600);
    expect(inSight(el)).toBe(true);
    vi.stubGlobal('visualViewport', { offsetTop: 0, height: 450 });
    expect(inSight(el)).toBe(false);
    vi.stubGlobal('visualViewport', { offsetTop: 200, height: 450 });
    expect(inSight(el)).toBe(true);
    vi.stubGlobal('visualViewport', { offsetTop: 550, height: 250 });
    expect(inSight(el)).toBe(false);
  });
});

describe('running only some tasks at once', () => {
  it('begins the next one as one ends, also where that failed, in their order', async () => {
    const run = limiter(2);
    const begun: string[] = [];
    const ends: Record<string, { ok: () => void; fail: (e: Error) => void }> = {};
    const task = (name: string) =>
      run(() => {
        begun.push(name);
        return new Promise<string>((resolve, reject) => (ends[name] = { ok: () => resolve(name), fail: reject }));
      });
    const [a, b, c, d] = [task('a'), task('b'), task('c'), task('d')];
    await vi.waitFor(() => expect(begun).toEqual(['a', 'b']));
    ends.b!.fail(new Error('refused'));
    await expect(b).rejects.toThrow('refused');
    await vi.waitFor(() => expect(begun).toEqual(['a', 'b', 'c']));
    ends.a!.ok();
    await expect(a).resolves.toBe('a');
    await vi.waitFor(() => expect(begun).toEqual(['a', 'b', 'c', 'd']));
    ends.c!.ok();
    ends.d!.ok();
    await Promise.all([c, d]);
    // All places are free again.
    const e = task('e');
    await vi.waitFor(() => expect(begun).toContain('e'));
    ends.e!.ok();
    await expect(e).resolves.toBe('e');
  });
});
