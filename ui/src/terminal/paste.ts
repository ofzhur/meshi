// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What is taken out of a text before it is pasted into a terminal, and what is
// asked about first. A web page may put more into the clipboard than it shows:
// a command that runs at once, or the end mark of a bracketed paste, after which
// the shell takes the rest as typed (docs/security.md, "The terminal").

/** The most that one paste may hold, in bytes: more is a file, and there are better ways for one. */
export const MAX_PASTE = 1 << 20;

/** The two marks of a bracketed paste, each with the two ways to begin them. */
const PASTE_MARKS = ['\u001b[200~', '\u001b[201~', '\u009b200~', '\u009b201~'];
/** Turns the direction of a text round, or is not to be seen at all. */
const UNSEEN = /\p{Cf}|\p{Zl}|\p{Zp}/gu;

/** The text without control characters, but for tab and line ends. */
export function cleanPaste(text: string): string {
  let out = text;
  for (const mark of PASTE_MARKS) out = out.replaceAll(mark, '');
  return out.replace(/\p{Cc}/gu, (c) => (c === '\t' || c === '\n' || c === '\r' ? c : ''));
}

/** Whether a shell without bracketed paste runs something of the text at once: it has a line end, be it the last thing in it. */
export function hasLineEnd(text: string): boolean {
  return /[\r\n]/.test(text);
}

/** How many lines the text has; a line end at its end begins no other. */
export function lineCount(text: string): number {
  const lines = text.split(/\r\n|\r|\n/);
  return lines.at(-1) === '' ? lines.length - 1 : lines.length;
}

/** The text as a person reads it before they agree to it: with a name for each character that cannot be seen. */
export function visibleText(text: string): string {
  return text.replace(UNSEEN, (c) => `⟨U+${(c.codePointAt(0) ?? 0).toString(16).toUpperCase().padStart(4, '0')}⟩`);
}
