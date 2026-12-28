// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The terminal on the screen: the library draws what a server sends, and this
// file decides what a server can do beside that, which is nothing, and what goes
// to the server of what a person types and pastes (docs/security.md, "The
// terminal"). It is the only file that knows the library.

import { FitAddon } from '@xterm/addon-fit';
import { Terminal } from '@xterm/xterm';
import '@xterm/xterm/css/xterm.css';
import { cleanPaste, hasLineEnd, MAX_PASTE } from './paste';
import type { Size } from './protocol';

export interface ScreenOptions {
  /** What a screen reader calls the place to type in. */
  label: string;
  fontSize: number;
  /** For the server: what a person types, and the answers that every terminal gives. */
  onData: (text: string) => void;
  /** The same, one byte for each character. */
  onBytes: (text: string) => void;
  onSize: (size: Size) => void;
  /** A paste that would run something at once: paste() goes on with this text when the person agrees. */
  onQuestion: (text: string) => void;
  /** Said of a paste: it was too long and went nowhere, or something was taken out of it. */
  onPaste: (what: 'too-long' | 'cleaned') => void;
  /** Whether Ctrl waits for the next key. */
  onCtrl: (waits: boolean) => void;
}

/** The keys that a touch screen has no key for. */
export type TouchKey = 'esc' | 'tab' | 'up' | 'down';

export interface Screen {
  readonly size: Size;
  /** Draws what the server sent; drawn is called once the library has read it. */
  write: (data: Uint8Array, drawn: () => void) => void;
  /** Takes keys and pastes, or not: before the shell is there and after its end the page has the keys. */
  take: (on: boolean) => void;
  /** Pastes a text that the person agreed to. */
  paste: (text: string) => void;
  press: (key: TouchKey) => void;
  /** Has Ctrl wait for the next key, or not any more. */
  ctrl: (waits: boolean) => void;
  focus: () => void;
  dispose: () => void;
}

/** More lines or columns than that meshi does not take. */
const MAX_SIDE = 1000;
/**
 * What the library gets at a time. It looks at the clock, and lets the browser do
 * something else, only between two pieces, and a few kilobytes that clear the
 * screen again and again take it a second.
 */
const PIECE = 2 << 10;
/**
 * The orders that the library carries out one step after the other, as often as
 * the server says: with two thousand million steps the browser stands still.
 */
const LINES = ['S', 'T', 'L', 'M'];
const COLUMNS = ['I', 'Z', 'b'];
/** A terminal has 256 colors, and an order for some has a number and a color, or a question, for each. */
const COLORS = 2 * 256;
/** No letter has more marks on it than this in any language (Unicode's Stream-Safe Text Format). */
const MAX_MARKS = 30;
/** So much of each second may go into how wide the letters are that nobody has drawn yet. */
const MEASURING_MS = 200;

const THEME = {
  background: '#0b0d12',
  foreground: '#ece9e4',
  cursor: '#eb9137',
  cursorAccent: '#0b0d12',
  selectionBackground: '#eb913766',
};

/** On a Mac Ctrl+C is the shell's alone: it copies with ⌘C. */
const onMac = () => /Mac|iPhone|iPad/.test(navigator.platform);

/** The character that Ctrl makes of another one: C becomes 0x03. */
function withCtrl(c: string): string {
  if (/^[a-z@A-Z[\\\]^_]$/.test(c)) return String.fromCharCode(c.toUpperCase().charCodeAt(0) & 0x1f);
  if (c === ' ') return '\0';
  return c === '?' ? '\x7f' : c;
}

/**
 * Has the library put no more than MAX_MARKS marks on a letter. It writes the
 * letter anew for each, so marks without end would hold the browser more and more.
 * What it knows of a character is a number whose lowest bit says that it belongs to
 * the letter before it, and from the fourth on there is room, here for the count. A
 * mark that is too much stands for itself, as one does that no letter comes before.
 */
function limitMarks(term: Terminal) {
  const { unicodeService } = (term as unknown as { _core: { unicodeService: { charProperties: (code: number, before: number) => number } } })._core;
  const known = unicodeService.charProperties.bind(unicodeService);
  unicodeService.charProperties = (code, before) => {
    const is = known(code, before);
    if ((is & 1) === 0) return is;
    const marks = (before >> 3) + 1;
    return marks > MAX_MARKS ? 0 : is | (marks << 3);
  };
}

/**
 * Has the library look no longer than MEASURING_MS of a second how wide letters are.
 * The browser lays each of them out by itself for that, once: a server that sends
 * others again and again would hold it up. What is left out stands as the font has
 * it, and is drawn anew a second later. Gives back what ends that.
 */
function limitMeasuring(term: Terminal): () => void {
  const { _core } = term as unknown as {
    _core: { _renderService: { _renderer: { value: { _widthCache: { _measure: (letter: string, font: number) => number } } } } };
  };
  const cache = _core._renderService._renderer.value._widthCache;
  const measure = cache._measure.bind(cache);
  let since = 0;
  let spent = 0;
  let anew: ReturnType<typeof setTimeout> | undefined;
  cache._measure = (letter, font) => {
    const at = performance.now();
    if (at - since >= 1000) [since, spent] = [at, 0];
    if (spent >= MEASURING_MS) {
      anew ??= setTimeout(() => {
        anew = undefined;
        term.refresh(0, term.rows - 1);
      }, 1000);
      return NaN;
    }
    const width = measure(letter, font);
    spent += performance.now() - at;
    return width;
  };
  return () => clearTimeout(anew);
}

function monospace(): string {
  return getComputedStyle(document.documentElement).getPropertyValue('--font-mono').trim() || 'monospace';
}

export function createScreen(el: HTMLElement, o: ScreenOptions): Screen {
  const term = new Terminal({
    fontFamily: monospace(),
    fontSize: o.fontSize,
    scrollback: 5000,
    cursorBlink: true,
    disableStdin: true,
    theme: THEME,
    // Else a drag selects nothing while a program on the server takes the mouse.
    macOptionClickForcesSelection: true,
    // The library's own words may hold what a server sent.
    logLevel: 'off',
    // No server moves or measures the window, and no text is a link.
    windowOptions: {},
    linkHandler: { activate: () => undefined },
  });
  // What a server says for the title and the icon (0, 1, 2), a link (8) or the
  // clipboard (52) goes no further than here, whatever a later library does with it.
  for (const code of [0, 1, 2, 8, 52]) term.parser.registerOscHandler(code, () => true);
  // No program that draws a screen asks for more steps than it has lines or columns.
  for (const final of LINES) term.parser.registerCsiHandler({ final }, ([n]) => typeof n === 'number' && n > term.rows);
  for (const final of COLUMNS) term.parser.registerCsiHandler({ final }, ([n]) => typeof n === 'number' && n > term.cols);
  // For each color that an order sets (4), asks for or sets back (104) the library makes its style anew.
  for (const code of [4, 104]) term.parser.registerOscHandler(code, (list) => list.split(';', COLORS + 1).length > COLORS);
  limitMarks(term);
  const fit = new FitAddon();
  term.loadAddon(fit);

  let takes = false;
  let ctrlWaits = false;
  let copying = false;

  const ctrl = (waits: boolean) => {
    if (ctrlWaits === waits) return;
    ctrlWaits = waits;
    o.onCtrl(waits);
  };

  term.onData((data) => {
    // An answer of the terminal, and a key that is several characters, begins with ESC.
    if (!ctrlWaits || data.startsWith('\x1b')) return o.onData(data);
    ctrl(false);
    o.onData([...data].length === 1 ? withCtrl(data) : data);
  });
  term.onBinary(o.onBytes);
  // The library says more of it than its types do, and meshi takes nothing else.
  term.onResize(({ cols, rows }) => o.onSize({ cols, rows }));

  // After the end there is nobody to send a key to: these move through what is still there.
  const move: Record<string, () => void> = {
    PageUp: () => term.scrollPages(-1),
    PageDown: () => term.scrollPages(1),
    Home: () => term.scrollToTop(),
    End: () => term.scrollToBottom(),
  };

  term.attachCustomKeyEventHandler((e) => {
    if (!takes) {
      if (e.type === 'keydown' && move[e.key] && !e.ctrlKey && !e.altKey && !e.metaKey) {
        e.preventDefault();
        move[e.key]?.();
      }
      return false;
    }
    if (e.type !== 'keydown') return true;
    if (e.key.toLowerCase() === 'c' && e.ctrlKey && !e.shiftKey && !e.altKey && !e.metaKey && !onMac() && term.hasSelection()) {
      // The browser copies. The next one interrupts again.
      copying = true;
      return false;
    }
    return true;
  });

  const paste = (raw: string) => {
    if (!takes || raw === '') return;
    // Ctrl waits for a key, not for a text: a pasted c is a c.
    ctrl(false);
    const text = cleanPaste(raw);
    if (new TextEncoder().encode(text).length > MAX_PASTE) return o.onPaste('too-long');
    if (text !== raw) o.onPaste('cleaned');
    if (text === '') return;
    if (hasLineEnd(text) && !term.modes.bracketedPasteMode) o.onQuestion(text);
    else term.paste(text);
  };

  // Every way for a text to come in other than typing it, before the library sees it.
  const stop = (e: Event) => {
    e.preventDefault();
    e.stopImmediatePropagation();
  };
  const onPaste = (e: ClipboardEvent) => {
    stop(e);
    paste(e.clipboardData?.getData('text/plain') ?? '');
  };
  const onDrop = (e: DragEvent) => {
    stop(e);
    paste(e.dataTransfer?.getData('text/plain') ?? '');
    term.focus();
  };
  const onDragOver = (e: DragEvent) => e.preventDefault();
  // The keyboard of a phone offers what is in the clipboard, and may give it as if it were typed.
  const onInput = (e: InputEvent) => {
    const text = e.data ?? e.dataTransfer?.getData('text/plain') ?? '';
    const pasted = /^insertFrom(Paste|Drop|Yank)/.test(e.inputType) || (e.inputType === 'insertText' && text.length > 1 && /\p{Cc}/u.test(text));
    if (!pasted || !e.cancelable) return;
    stop(e);
    paste(text);
  };
  const onCopied = () => {
    if (!copying) return;
    copying = false;
    term.clearSelection();
  };
  // A finger moves through what was shown before. The library knows only the wheel of a mouse.
  let fingerAt: number | null = null;
  const onFinger = (e: TouchEvent) => {
    fingerAt = e.touches.length === 1 ? (e.touches[0]?.clientY ?? null) : null;
  };
  const onFingerMoves = (e: TouchEvent) => {
    const y = e.touches[0]?.clientY;
    const line = (term.element?.querySelector('.xterm-screen')?.clientHeight ?? 0) / term.rows;
    if (fingerAt === null || y === undefined || e.touches.length !== 1 || line <= 0) return;
    const lines = Math.trunc((fingerAt - y) / line);
    if (lines === 0) return;
    fingerAt -= lines * line;
    term.scrollLines(lines);
  };
  el.addEventListener('paste', onPaste, true);
  el.addEventListener('drop', onDrop, true);
  el.addEventListener('dragover', onDragOver, true);
  el.addEventListener('beforeinput', onInput, true);
  el.addEventListener('copy', onCopied);
  for (const e of ['touchstart', 'touchend', 'touchcancel'] as const) el.addEventListener(e, onFinger, { passive: true });
  el.addEventListener('touchmove', onFingerMoves, { passive: true });

  term.open(el);
  const forgetWidths = limitMeasuring(term);
  // Else the browser takes the finger for the page. Two fingers make it larger, as everywhere.
  el.style.touchAction = 'pinch-zoom';
  term.textarea?.setAttribute('aria-label', o.label);
  term.textarea?.setAttribute('autocomplete', 'off');
  // An iPhone zooms into the page for a field with smaller letters.
  if (term.textarea) term.textarea.style.fontSize = '16px';

  const refit = () => {
    const size = fit.proposeDimensions();
    if (!size || !Number.isFinite(size.cols) || !Number.isFinite(size.rows) || el.clientHeight < o.fontSize) return;
    term.resize(Math.min(size.cols, MAX_SIDE), Math.min(size.rows, MAX_SIDE));
  };
  refit();
  let frame = 0;
  const observer =
    typeof ResizeObserver === 'undefined'
      ? null
      : new ResizeObserver(() => {
          cancelAnimationFrame(frame);
          frame = requestAnimationFrame(refit);
        });
  observer?.observe(el);

  return {
    get size() {
      return { cols: term.cols, rows: term.rows };
    },
    write: (data, drawn) => {
      let at = 0;
      for (; data.length - at > PIECE; at += PIECE) term.write(data.subarray(at, at + PIECE));
      term.write(data.subarray(at), drawn);
    },
    take: (on) => {
      takes = on;
      term.options.disableStdin = !on;
      term.options.cursorBlink = on;
      if (on) return;
      ctrl(false);
      term.options.cursorInactiveStyle = 'none';
      term.blur();
    },
    paste: (text) => {
      if (!takes) return;
      ctrl(false);
      term.paste(text);
    },
    press: (key) => {
      if (!takes) return;
      const arrow = term.modes.applicationCursorKeysMode ? '\x1bO' : '\x1b[';
      term.input({ esc: '\x1b', tab: '\t', up: `${arrow}A`, down: `${arrow}B` }[key]);
    },
    ctrl,
    focus: () => term.focus(),
    dispose: () => {
      observer?.disconnect();
      cancelAnimationFrame(frame);
      forgetWidths();
      el.removeEventListener('paste', onPaste, true);
      el.removeEventListener('drop', onDrop, true);
      el.removeEventListener('dragover', onDragOver, true);
      el.removeEventListener('beforeinput', onInput, true);
      el.removeEventListener('copy', onCopied);
      for (const e of ['touchstart', 'touchend', 'touchcancel'] as const) el.removeEventListener(e, onFinger);
      el.removeEventListener('touchmove', onFingerMoves);
      term.dispose();
    },
  };
}
