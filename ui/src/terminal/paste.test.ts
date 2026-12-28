// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { cleanPaste, hasLineEnd, lineCount, visibleText } from './paste';

describe('a text that is pasted', () => {
  it('loses each control character but tab and line ends', () => {
    const all = Array.from({ length: 0xa0 }, (_, i) => String.fromCharCode(i));
    const printable = all.slice(0x20, 0x7f).join('');
    expect(cleanPaste(all.join(''))).toBe(`\t\n\r${printable}`);
  });

  it('keeps every letter of every language, and signs of more than one character', () => {
    const text = 'Grüße, 你好, שלום, 👩‍💻, e\u0301 – ~#{[|]}\\';
    expect(cleanPaste(text)).toBe(text);
  });

  it.each([
    ['the end mark', 'echo one\x1b[201~; echo two', 'echo one; echo two'],
    ['the begin mark', '\x1b[200~echo one', 'echo one'],
    ['the end mark with the single character for ESC [', 'echo one\x9b201~; echo two', 'echo one; echo two'],
    ['a mark that is whole only when another one is taken out', 'a\x1b[2\x1b[201~01~b', 'a[201~b'],
  ])('loses %s of a bracketed paste', (_, text, clean) => {
    expect(cleanPaste(text)).toBe(clean);
  });

  it.each([
    ['ls -l', false, 1],
    ['ls\n', true, 1],
    ['ls\r', true, 1],
    ['ls\r\nuptime', true, 2],
    ['a\n\nb\n', true, 3],
  ])('runs something at once: %j', (text, runs, lines) => {
    expect(hasLineEnd(text)).toBe(runs);
    expect(lineCount(text)).toBe(lines);
  });

  it('is shown with a name for what cannot be seen, or turns the text round', () => {
    expect(visibleText('rm\u200b -rf \u202e/tmp\u2028')).toBe('rm⟨U+200B⟩ -rf ⟨U+202E⟩/tmp⟨U+2028⟩');
    expect(visibleText('ls -l\n')).toBe('ls -l\n');
  });
});
