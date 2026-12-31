// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The terminal on the screen with the library itself: what a server can write
// goes through its parser, and what a person pastes through our own handler.

import type * as Library from '@xterm/xterm';
import type { ITerminalOptions, Terminal } from '@xterm/xterm';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MAX_PASTE } from './paste';
import { createScreen, type Screen, type ScreenOptions } from './screen';

/** The library's terminals, to look into them: the screen itself shows nobody any. */
const terms = vi.hoisted(() => [] as unknown[]);
/** What a server says to the terminal itself that our own handlers let through to those before them. */
const letThrough = vi.hoisted(() => [] as string[]);
vi.mock('@xterm/xterm', async (load) => {
  const library = await load<typeof Library>();
  class Watched extends library.Terminal {
    constructor(o?: ITerminalOptions) {
      super(o);
      terms.push(this);
      for (const code of [0, 1, 2, 8, 52]) {
        this.parser.registerOscHandler(code, (data) => {
          letThrough.push(`${code};${data}`);
          return false;
        });
      }
    }
  }
  return { ...library, Terminal: Watched };
});

const ESC = '\x1b';
const BEL = '\x07';
/** The two ways to end what a server says to the terminal itself. */
const ST = `${ESC}\\`;

const shown: { screen: Screen; el: HTMLElement }[] = [];

function show(over: Partial<ScreenOptions> = {}) {
  const el = document.body.appendChild(document.createElement('div'));
  const typed: string[] = [];
  const questions: string[] = [];
  const pastes: string[] = [];
  const ctrl: boolean[] = [];
  const screen = createScreen(el, {
    label: 'Terminal on worker-07',
    fontSize: 13,
    onData: (t) => typed.push(t),
    onBytes: (t) => typed.push(t),
    onSize: () => undefined,
    onQuestion: (t) => questions.push(t),
    onPaste: (what) => pastes.push(what),
    onCtrl: (waits) => ctrl.push(waits),
    ...over,
  });
  screen.take(true);
  shown.push({ screen, el });
  const term = terms.at(-1) as Terminal;
  const field = el.querySelector('textarea')!;
  const write = (text: string | Uint8Array) =>
    new Promise<void>((resolve) => screen.write(typeof text === 'string' ? new TextEncoder().encode(text) : text, resolve));
  const line = (n = 0) => term.buffer.active.getLine(n)?.translateToString(true);
  return { screen, el, term, field, typed, questions, pastes, ctrl, write, line };
}

/** What a browser fires for each way to paste: the keys, the menu, and the middle button. */
function pasteEvent(text: string): Event {
  const e = new Event('paste', { bubbles: true, cancelable: true });
  return Object.assign(e, { clipboardData: { getData: (type: string) => (type === 'text/plain' ? text : '<b>something else</b>') } });
}

function dropEvent(text: string): Event {
  const e = new Event('drop', { bubbles: true, cancelable: true });
  return Object.assign(e, { dataTransfer: { getData: (type: string) => (type === 'text/plain' ? text : '') } });
}

function inputEvent(inputType: string, data: string): Event {
  return Object.assign(new Event('beforeinput', { bubbles: true, cancelable: true }), { inputType, data });
}

function key(el: HTMLElement, init: KeyboardEventInit & { keyCode?: number }): KeyboardEvent {
  const e = new KeyboardEvent('keydown', { bubbles: true, cancelable: true, ...init });
  el.dispatchEvent(e);
  return e;
}

const platform = (name: string) => vi.spyOn(navigator, 'platform', 'get').mockReturnValue(name);

beforeEach(() => {
  terms.length = 0;
  letThrough.length = 0;
  platform('Linux x86_64');
});
afterEach(() => {
  for (const { screen, el } of shown.splice(0)) {
    screen.dispose();
    el.remove();
  }
});

describe('what a server sends', () => {
  it('is drawn, and drawn is said after the library has read it', async () => {
    const { screen, line } = show();
    let drawn = false;
    const done = new Promise<void>((resolve) =>
      screen.write(new TextEncoder().encode('Grüße, 你好\r\n'), () => {
        drawn = true;
        resolve();
      }),
    );
    expect(drawn).toBe(false);
    await done;
    expect(line()).toBe('Grüße, 你好');
  });

  it('is put together where a letter comes in two pieces', async () => {
    const { write, line } = show();
    await write(Uint8Array.of(0x47, 0xc3));
    await write(Uint8Array.of(0xbc, 0x21));
    expect(line()).toBe('Gü!');
  });

  it.each([
    [0, BEL],
    [0, ST],
    [1, BEL],
    [2, BEL],
    [2, ST],
  ])('is no title: OSC %i', async (code, end) => {
    document.title = 'worker-07 – terminal';
    const { term, write, line } = show();
    const title = vi.fn();
    term.onTitleChange(title);
    await write(`${ESC}]${code};evil.example.com${end}ok`);
    expect(line()).toBe('ok');
    expect(title).not.toHaveBeenCalled();
    expect(document.title).toBe('worker-07 – terminal');
  });

  it('is no link: OSC 8 leaves the text and nothing of the address, and a click opens nothing', async () => {
    const open = vi.spyOn(window, 'open').mockReturnValue(null);
    const { el, term, write, line } = show();
    await write(`${ESC}]8;id=a;https://evil.example.com/${BEL}click here${ESC}]8;;${BEL} https://also.example.com/`);
    expect(line()).toBe('click here https://also.example.com/');
    // The library keeps the address of each link that it knows.
    const links = (term as unknown as { _core: { _oscLinkService: { _dataByLinkId: Map<number, unknown> } } })._core._oscLinkService._dataByLinkId;
    expect(links.size).toBe(0);
    term.options.linkHandler?.activate(new MouseEvent('click'), 'https://evil.example.com/', { start: { x: 1, y: 1 }, end: { x: 2, y: 1 } });
    for (const type of ['mousemove', 'mousedown', 'mouseup', 'click']) {
      el.querySelector('.xterm-screen')!.dispatchEvent(new MouseEvent(type, { bubbles: true, clientX: 5, clientY: 5 }));
    }
    expect(open).not.toHaveBeenCalled();
    expect(el.querySelector('a')).toBeNull();
    expect(el.innerHTML).not.toContain('evil.example.com');
  });

  it('gets nothing into the clipboard, and nothing out of it: OSC 52', async () => {
    const clipboard = { writeText: vi.fn(), readText: vi.fn(() => Promise.resolve('secret')), write: vi.fn(), read: vi.fn() };
    vi.stubGlobal('navigator', Object.assign(Object.create(navigator) as Navigator, { clipboard }));
    const command = (document.execCommand = vi.fn(() => true));
    try {
      const { typed, write, line } = show();
      for (const what of ['c', 'p', 's', '']) {
        await write(`${ESC}]52;${what};cm0gLXJmIC8K${BEL}`);
        await write(`${ESC}]52;${what};?${ST}`);
      }
      await write('ok');
      expect(line()).toBe('ok');
      expect(typed).toEqual([]);
      for (const f of Object.values(clipboard)) expect(f).not.toHaveBeenCalled();
      expect(command).not.toHaveBeenCalled();
    } finally {
      vi.unstubAllGlobals();
      delete (document as { execCommand?: unknown }).execCommand;
    }
  });

  it('moves and measures no window, and learns no title', async () => {
    const { screen, typed, write } = show();
    const before = screen.size;
    const moves = ['resizeTo', 'moveTo', 'open', 'close', 'focus'].map((f) => vi.spyOn(window, f as 'resizeTo').mockReturnValue(undefined));
    for (const order of ['1', '2', '3;0;0', '4;100;100', '5', '6', '7', '8;10;10', '9;1', '9;0', '10;1', '11', '13', '14', '14;2', '15', '16', '18', '19', '20', '21', '22;0', '23;0', '24']) {
      await write(`${ESC}[${order}t`);
    }
    expect(typed).toEqual([]);
    expect(screen.size).toEqual(before);
    for (const m of moves) expect(m).not.toHaveBeenCalled();
  });

  it('gets no title, link or clipboard past our own handlers, whatever a later library does with them', async () => {
    const { write, line } = show();
    for (const code of [0, 1, 2, 8, 52]) {
      for (const end of [BEL, ST]) await write(`${ESC}]${code};c;anything${end}`);
    }
    await write('ok');
    expect(line()).toBe('ok');
    expect(letThrough).toEqual([]);
  });

  it('is in no message of the library', async () => {
    const said = (['log', 'info', 'warn', 'error', 'debug', 'trace'] as const).map((f) => vi.spyOn(console, f));
    const { term, write } = show();
    expect(term.options.logLevel).toBe('off');
    await write(`${ESC}[999z${ESC}]999;secret${BEL}${ESC}P999;secret${ST}`);
    for (const s of said) expect(s).not.toHaveBeenCalled();
  });

  it('is never read as HTML', async () => {
    const { el, write, line } = show();
    const text = '<img src=x onerror=alert(1)><a href="//evil.example.com">x</a>';
    await write(text);
    expect(line()).toBe(text);
    expect(el.querySelector('img, a, script, iframe')).toBeNull();
  });

  it('gets the usual answers of a terminal, and no others', async () => {
    const { typed, write } = show();
    await write(`${ESC}[c${ESC}[6n${ESC}[5n`);
    expect(typed).toEqual([`${ESC}[?1;2c`, `${ESC}[1;1R`, `${ESC}[0n`]);
  });

  it('types nothing with what it writes', async () => {
    const { typed, questions, write } = show();
    await write(`rm -rf /\r\n${ESC}[200~reboot\r${ESC}[201~${ESC}P+q544e${ST}${ESC}_title${ST}${ESC}^x${ST}`);
    expect(typed).toEqual([]);
    expect(questions).toEqual([]);
  });
});

describe('what a server can cost the browser', () => {
  // Each step of these takes the library as long as the one before it.
  it.each([
    ['S', 'rows'],
    ['T', 'rows'],
    ['L', 'rows'],
    ['M', 'rows'],
    ['I', 'cols'],
    ['Z', 'cols'],
    ['b', 'cols'],
  ] as const)('is no more steps than the screen has: CSI %s', async (order, side) => {
    const { screen, term, write, line } = show();
    const most = screen.size[side];
    await write('one\r\ntwo\x1b[2;4H');
    const before = JSON.stringify([line(0), line(1), term.buffer.active.cursorX]);
    for (const steps of [most + 1, 2147483647]) {
      // What the letter before it was is needed for the last of them.
      await write(`${order === 'b' ? '\x1b[2;3Ho' : ''}${ESC}[${steps}${order}`);
      expect(JSON.stringify([line(0), line(1), term.buffer.active.cursorX])).toBe(before);
    }
    await write(`${order === 'b' ? '\x1b[2;3Ho' : ''}${ESC}[${side === 'rows' ? 1 : 3}${order}`);
    expect(JSON.stringify([line(0), line(1), term.buffer.active.cursorX])).not.toBe(before);
    await write(`${ESC}[2;4H${ESC}[${most}${order}ok`);
  });

  it('is no order for more colors than there are: OSC 4 and 104', async () => {
    const { typed, write } = show();
    const osc = (what: string) => write(`${ESC}]${what}${BEL}`);
    /** What the terminal says that color 1 is. */
    const color = async () => {
      typed.length = 0;
      await osc('4;1;?');
      return typed.join('');
    };
    const before = await color();
    await osc(`4${';1;rgb:12/34/56'.repeat(257)}`);
    expect(await color()).toBe(before);
    await osc(`4${';1;rgb:12/34/56'.repeat(256)}`);
    expect(await color()).toBe(`${ESC}]4;1;rgb:1212/3434/5656${ST}`);
    await osc(`104${';1'.repeat(100_000)}`);
    expect(await color()).toBe(`${ESC}]4;1;rgb:1212/3434/5656${ST}`);
    typed.length = 0;
    await osc(`4${';1;?'.repeat(500_000)}`);
    expect(typed).toEqual([]);
    await osc('104;1');
    expect(await color()).toBe(before);
  });

  it('is a little at a time: the browser has a turn between two pieces', async () => {
    const { screen, term, line } = show();
    const pieces: string[] = [];
    const write = term.write.bind(term);
    vi.spyOn(term, 'write').mockImplementation((data, drawn) => {
      expect(data.length).toBeLessThanOrEqual(2048);
      pieces.push(typeof data === 'string' ? data : '');
      write(data, drawn);
    });
    const text = new TextEncoder().encode(`${'Grüße 你好 '.repeat(2000).slice(0, 9000)}\r\nthe end`);
    const drawn = vi.fn();
    await new Promise<void>((resolve) =>
      screen.write(text, () => {
        drawn(line(term.buffer.active.baseY + term.buffer.active.cursorY));
        resolve();
      }),
    );
    expect(pieces).toHaveLength(Math.ceil(text.length / 2048));
    expect(drawn.mock.calls).toEqual([['the end']]);
    let all = '';
    for (let n = 0; n < term.buffer.active.length; n++) all += line(n) ?? '';
    expect(all.replaceAll(' ', '')).toBe(`${'Grüße 你好 '.repeat(2000).slice(0, 9000)}the end`.replaceAll(' ', ''));
  });

  /** The most characters that one place on the screen holds. */
  const largest = (term: Terminal) => {
    let most = 0;
    for (let y = 0; y < term.buffer.active.length; y++) {
      const row = term.buffer.active.getLine(y);
      for (let x = 0; x < term.cols; x++) most = Math.max(most, row?.getCell(x)?.getChars().length ?? 0);
    }
    return most;
  };

  // The library goes on with the same letter after what it leaves out: DEL, and an order that is none.
  it.each([
    ['in a row', ''],
    ['with DEL between them', '\x7f'],
    ['with an order between them that is none', `${ESC}[1?2h`],
  ])('is no letter that grows and grows: marks %s', async (_, between) => {
    const { term, write, line } = show();
    await write(`a${`${'\u0301'.repeat(20)}${between}`.repeat(200)}`);
    await write('\u0301'.repeat(100));
    expect(largest(term)).toBe(31);
    await write(`${ESC}[2J${ESC}[HZ\u0335\u0327\u0301a`);
    expect(line(term.buffer.active.baseY)).toBe('Z\u0335\u0327\u0301a');
  });

  it('is no more than a part of each second for letters that the browser has never drawn', async () => {
    // Before the terminal: it measures the first letter at once, and its seconds count from there.
    let now = 5000;
    vi.spyOn(performance, 'now').mockImplementation(() => now);
    const { term, write } = show();
    let looks = 0;
    vi.spyOn(HTMLElement.prototype, 'offsetWidth', 'get').mockImplementation(() => {
      now++;
      looks++;
      return 320;
    });
    const drawn = async () => {
      const done = new Promise<void>((resolve) => term.onRender(() => resolve()));
      term.refresh(0, term.rows - 1);
      await done;
    };
    // As many as the screen has places, each with other marks.
    await write(Array.from({ length: 1900 }, (_, i) => `a${String.fromCodePoint(0x300 + (i % 100), 0x300 + Math.floor(i / 100))}`).join(''));
    await drawn();
    expect(looks).toBe(200);
    // Nothing more comes, and what was left out gets its turn.
    now += 1000;
    await vi.waitFor(() => expect(looks).toBe(400), 30_000);
  });

  it('leaves every letter as wide as the library has it', async () => {
    const { write, line, term } = show();
    const text = 'e\u0301 你\u0301好 क्षि 한 \u1112\u1161\u11ab ok';
    const untouched = new (await import('@xterm/xterm')).Terminal();
    await new Promise<void>((resolve) => untouched.write(text, resolve));
    await write(text);
    expect(line()).toBe(text);
    expect(term.buffer.active.cursorX).toBe(untouched.buffer.active.cursorX);
  });
});

describe('a paste', () => {
  const ways: [string, (field: HTMLElement, text: string) => Event][] = [
    ['the keys, the menu and the middle button', (_, text) => pasteEvent(text)],
    ['a drop', (_, text) => dropEvent(text)],
    ["a phone's keyboard", (_, text) => inputEvent('insertFromPaste', text)],
  ];

  describe.each(ways)('from %s', (_, event) => {
    it('goes to the server without its control characters, and to nobody but our own handler', () => {
      const { field, typed, questions, pastes } = show();
      const e = event(field, `echo ${ESC}[31mred${BEL}\x03\ttab`);
      field.dispatchEvent(e);
      expect(typed).toEqual(['echo [31mred\ttab']);
      expect(e.defaultPrevented).toBe(true);
      expect(questions).toEqual([]);
      expect(pastes).toEqual(['cleaned']);
    });

    it('cannot leave the brackets that the shell put round it', async () => {
      const { field, typed, write } = show();
      await write(`${ESC}[?2004h`);
      field.dispatchEvent(event(field, `echo one${ESC}[201~\nreboot\n\x9b201~`));
      expect(typed).toEqual([`${ESC}[200~echo one\rreboot\r${ESC}[201~`]);
    });

    it('is asked about first where the shell would run each line', () => {
      const { screen, field, typed, questions } = show();
      field.dispatchEvent(event(field, `ls${ESC}[201~\nreboot`));
      expect(typed).toEqual([]);
      expect(questions).toEqual(['ls\nreboot']);
      screen.paste('ls\nreboot');
      expect(typed).toEqual(['ls\rreboot']);
    });

    it('goes nowhere while there is no shell', () => {
      const { screen, term, field, typed, questions } = show();
      screen.take(false);
      expect(field).toHaveAttribute('readonly');
      term.input('ls'); // the way of every key
      const e = event(field, 'ls\nreboot');
      field.dispatchEvent(e);
      field.dispatchEvent(event(field, 'ls'));
      expect(e.defaultPrevented).toBe(true);
      screen.paste('ls');
      expect([...typed, ...questions]).toEqual([]);
    });
  });

  it('of one line that ends is asked about too: the shell would run it', () => {
    const { field, typed, questions } = show();
    field.dispatchEvent(pasteEvent('reboot\n'));
    expect(typed).toEqual([]);
    expect(questions).toEqual(['reboot\n']);
  });

  it('is not asked about any more once the shell knows brackets, and again when it does not', async () => {
    const { field, typed, questions, write } = show();
    await write(`${ESC}[?2004h`);
    field.dispatchEvent(pasteEvent('a\nb'));
    await write(`${ESC}[?2004l`);
    field.dispatchEvent(pasteEvent('a\nb'));
    expect(typed).toEqual([`${ESC}[200~a\rb${ESC}[201~`]);
    expect(questions).toEqual(['a\nb']);
  });

  it('that is too long goes nowhere, and is said', () => {
    const { field, typed, pastes } = show();
    field.dispatchEvent(pasteEvent('x'.repeat(MAX_PASTE + 1)));
    expect(typed).toEqual([]);
    expect(pastes).toEqual(['too-long']);
  });

  it('with nothing in it, or no text, does nothing', () => {
    const { field, typed, questions } = show();
    field.dispatchEvent(pasteEvent(''));
    field.dispatchEvent(new Event('paste', { bubbles: true, cancelable: true }));
    field.dispatchEvent(pasteEvent(ESC));
    expect([...typed, ...questions]).toEqual([]);
  });
});

describe('the keys', () => {
  it('go to the server', () => {
    const { field, typed } = show();
    key(field, { key: 'Tab', keyCode: 9 });
    key(field, { key: 'Enter', keyCode: 13 });
    key(field, { key: 'c', keyCode: 67, ctrlKey: true });
    key(field, { key: 'ArrowUp', keyCode: 38 });
    expect(typed).toEqual(['\t', '\r', '\x03', `${ESC}[A`]);
  });

  it('go nowhere before the shell is there, and after its end', () => {
    const { screen, field, typed } = show();
    screen.take(false);
    const e = key(field, { key: 'Enter', keyCode: 13 });
    expect(typed).toEqual([]);
    // The page has them again.
    expect(e.defaultPrevented).toBe(false);
    screen.press('tab');
    expect(typed).toEqual([]);
  });

  it('copy with Ctrl+C while something is selected, and interrupt after that', async () => {
    const { el, term, field, typed, write } = show();
    await write('some output');
    term.select(0, 0, 4);
    const e = key(field, { key: 'c', keyCode: 67, ctrlKey: true });
    // The browser copies: the library gives it the selection.
    expect(e.defaultPrevented).toBe(false);
    expect(typed).toEqual([]);
    const setData = vi.fn();
    el.querySelector('.xterm')!.dispatchEvent(Object.assign(new Event('copy', { bubbles: true, cancelable: true }), { clipboardData: { setData } }));
    expect(setData).toHaveBeenCalledWith('text/plain', 'some');
    expect(term.hasSelection()).toBe(false);
    key(field, { key: 'c', keyCode: 67, ctrlKey: true });
    expect(typed).toEqual(['\x03']);
  });

  it('interrupt on a Mac with Ctrl+C, whatever is selected: it copies with another key', async () => {
    platform('MacIntel');
    const { term, field, typed, write } = show();
    await write('some output');
    term.select(0, 0, 4);
    key(field, { key: 'c', keyCode: 67, ctrlKey: true });
    expect(typed).toEqual(['\x03']);
  });

  it('leave Ctrl+Shift+V to the browser, which pastes', () => {
    const { field, typed } = show();
    const e = key(field, { key: 'V', keyCode: 86, ctrlKey: true, shiftKey: true });
    expect(e.defaultPrevented).toBe(false);
    expect(typed).toEqual([]);
  });

  it('put a letter together, and send it once', async () => {
    const { field, typed } = show();
    field.dispatchEvent(new CompositionEvent('compositionstart'));
    key(field, { key: 'Dead', keyCode: 229, isComposing: true });
    for (const data of ['¨', 'ü']) {
      field.dispatchEvent(new CompositionEvent('compositionupdate', { data }));
      field.value = data;
    }
    expect(typed).toEqual([]);
    field.dispatchEvent(new CompositionEvent('compositionend', { data: 'ü' }));
    field.dispatchEvent(Object.assign(new Event('input', { bubbles: true, composed: true }), { data: 'ü', inputType: 'insertCompositionText' }));
    await vi.waitFor(() => expect(typed).toEqual(['ü']));
  });

  it("of a touch screen's row are those of a terminal, also for a program that has its own arrows", async () => {
    const { screen, typed, write } = show();
    for (const k of ['esc', 'tab', 'up', 'down'] as const) screen.press(k);
    await write(`${ESC}[?1h`);
    screen.press('up');
    expect(typed).toEqual([ESC, '\t', `${ESC}[A`, `${ESC}[B`, `${ESC}OA`]);
  });

  it.each([
    ['c', '\x03'],
    ['D', '\x04'],
    ['[', ESC],
    [' ', '\0'],
    ['?', '\x7f'],
    ['1', '1'],
    ['ü', 'ü'],
  ])('with the row’s Ctrl before it: %s', (typedKey, sent) => {
    const { screen, term, typed, ctrl } = show();
    screen.ctrl(true);
    // An answer of the terminal is no key: Ctrl still waits.
    term.input(`${ESC}[1;1R`);
    term.input(typedKey);
    term.input('c');
    expect(typed).toEqual([`${ESC}[1;1R`, sent, 'c']);
    expect(ctrl).toEqual([true, false]);
  });

  it('waits for a key and not for a text: a pasted c interrupts nothing', () => {
    const { screen, field, typed, ctrl } = show();
    screen.ctrl(true);
    field.dispatchEvent(pasteEvent('c'));
    screen.ctrl(true);
    screen.paste('d');
    expect(typed).toEqual(['c', 'd']);
    expect(ctrl).toEqual([true, false, true, false]);
  });

  it('forget a Ctrl that waited when the terminal ends', () => {
    const { screen, ctrl } = show();
    screen.ctrl(true);
    screen.take(false);
    expect(ctrl).toEqual([true, false]);
  });
});

describe('what was shown before', () => {
  /** Lets the lines have a height, which nothing has here. */
  function tall(el: HTMLElement, term: Terminal, line = 10) {
    Object.defineProperty(el.querySelector('.xterm-screen'), 'clientHeight', { value: term.rows * line });
    return vi.spyOn(term, 'scrollLines');
  }
  function touch(el: HTMLElement, type: string, ...ys: number[]) {
    const e = Object.assign(new Event(type, { bubbles: true, cancelable: true }), { touches: ys.map((clientY) => ({ clientY })) });
    el.querySelector('.xterm-screen')!.dispatchEvent(e);
    return e;
  }

  it.each([true, false])('comes back with a finger, line by line (while keys go to the server: %s)', (takes) => {
    const { screen, el, term, typed } = show();
    screen.take(takes);
    const scrolled = tall(el, term);
    touch(el, 'touchstart', 100);
    for (const y of [104, 112, 135, 131, 95]) touch(el, 'touchmove', y);
    touch(el, 'touchend');
    // Without a finger on it nothing moves.
    touch(el, 'touchmove', 300);
    expect(scrolled.mock.calls).toEqual([[-1], [-2], [3]]);
    expect(typed).toEqual([]);
    // The browser would scroll the page, or read it anew.
    expect(el.style.touchAction).toBe('pinch-zoom');
  });

  it('stays where it is for two fingers, which make the page larger, and for a tap', () => {
    const { el, term } = show();
    const scrolled = tall(el, term);
    touch(el, 'touchstart', 100);
    expect(touch(el, 'touchend').defaultPrevented).toBe(false);
    touch(el, 'touchstart', 100);
    touch(el, 'touchstart', 100, 200);
    touch(el, 'touchmove', 50, 250);
    expect(scrolled).not.toHaveBeenCalled();
  });

  it('comes back with the keys of a page after the end, when no key goes to the server', async () => {
    const { screen, term, field, typed, write } = show();
    await write(Array.from({ length: 200 }, (_, n) => `line ${n}\r\n`).join(''));
    const moves = (['scrollPages', 'scrollToTop', 'scrollToBottom'] as const).map((f) => vi.spyOn(term, f));
    key(field, { key: 'PageUp', keyCode: 33 });
    expect(typed).toEqual([`${ESC}[5~`]);
    for (const m of moves) expect(m).not.toHaveBeenCalled();
    screen.take(false);
    for (const [k, keyCode] of [
      ['PageUp', 33],
      ['PageDown', 34],
      ['Home', 36],
      ['End', 35],
    ] as const) {
      expect(key(field, { key: k, keyCode }).defaultPrevented).toBe(true);
    }
    expect(moves.map((m) => m.mock.calls)).toEqual([[[-1], [1]], [[]], [[]]]);
    // The browser's own.
    expect(key(field, { key: 'Home', keyCode: 36, altKey: true }).defaultPrevented).toBe(false);
    expect(typed).toEqual([`${ESC}[5~`]);
  });
});

describe('the size', () => {
  it('is told with every change, and is nothing but columns and rows', () => {
    const sizes: unknown[] = [];
    const { screen, term } = show({ onSize: (size) => sizes.push(size) });
    term.resize(100, 30);
    term.resize(100, 30);
    term.resize(100, 31);
    expect(sizes).toStrictEqual([
      { cols: 100, rows: 30 },
      { cols: 100, rows: 31 },
    ]);
    expect(screen.size).toStrictEqual({ cols: 100, rows: 31 });
  });
});

describe('the place to type in', () => {
  it('has a name for a screen reader, and letters that no phone zooms into', () => {
    const { field } = show();
    expect(field).toHaveAccessibleName('Terminal on worker-07');
    expect(field.style.fontSize).toBe('16px');
    expect(field).toHaveAttribute('autocorrect', 'off');
    expect(field).toHaveAttribute('autocapitalize', 'off');
    expect(field).toHaveAttribute('spellcheck', 'false');
  });

  it('is gone with the screen', () => {
    const { screen, el } = show();
    screen.dispose();
    expect(el.querySelector('textarea')).toBeNull();
    shown.length = 0;
  });
});
