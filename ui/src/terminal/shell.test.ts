// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { FakeSocket } from '../test/mockTerminal';
import { endOf } from './protocol';
import type { Screen, ScreenOptions } from './screen';
import { END_WARNING_MS, GIVEN_UP_MS, LOST_MS, QUIET_MS, Shell, SIGN_MS, SILENCE_MS, type ShellOptions } from './shell';

const MINUTE = 60_000;
const REQUEST = { login: 'root 22 SHA256:example', looked: false, confirm: '', ticket: 'example-ticket', page: '' };

/** A screen that draws nothing, and keeps what it is told. */
function fakeScreen() {
  const calls: string[] = [];
  const written: string[] = [];
  let options: ScreenOptions | undefined;
  const screen: Screen = {
    size: { cols: 80, rows: 24 },
    write: (data, drawn) => {
      written.push(new TextDecoder().decode(data));
      drawn();
    },
    take: (on) => calls.push(`take ${on}`),
    paste: (text) => {
      calls.push(`paste ${text}`);
      options?.onData(text);
    },
    press: (key) => calls.push(`press ${key}`),
    ctrl: (waits) => options?.onCtrl(waits),
    focus: () => calls.push('focus'),
    dispose: () => calls.push('dispose'),
  };
  const create = (_: HTMLElement, o: ScreenOptions) => {
    options = o;
    return screen;
  };
  return { calls, written, create, person: () => options! };
}

const shells: Shell[] = [];

function start(over: Partial<ShellOptions> = {}) {
  const s = fakeScreen();
  let socket: FakeSocket | undefined;
  const reach = vi.fn(() => Promise.resolve(true));
  const onEnd = vi.fn();
  const shell = new Shell(document.createElement('div'), {
    url: 'ws://localhost/terminal',
    request: REQUEST,
    label: 'Terminal on worker-07',
    fontSize: 13,
    createScreen: s.create,
    makeSocket: (url) => (socket = new FakeSocket(url)),
    reach,
    onPaste: () => undefined,
    onEnd,
    ...over,
  });
  shells.push(shell);
  return { shell, socket: socket!, screen: s, reach, onEnd };
}

function open(how: Parameters<FakeSocket['opened']>[0] = {}, over: Partial<ShellOptions> = {}) {
  const s = start(over);
  s.socket.accept();
  s.socket.opened(how);
  return s;
}

/** Whether the browser would ask before it closes the tab. */
function asksBeforeUnload(): boolean {
  const e = new Event('beforeunload', { cancelable: true });
  window.dispatchEvent(e);
  return e.defaultPrevented;
}

const press = () => window.dispatchEvent(new KeyboardEvent('keydown', { key: 'a' }));

beforeEach(() => vi.useFakeTimers({ now: Date.UTC(2026, 11, 12, 10) }));
afterEach(() => {
  for (const s of shells.splice(0)) s.dispose();
  vi.useRealTimers();
});

describe('a shell', () => {
  it('gives the terminal the keys once it is open, and takes them away at the end', () => {
    const { shell, socket, screen, onEnd } = start();
    expect(shell.now()).toMatchObject({ at: 'connecting', opened: false });
    socket.accept();
    expect(screen.calls).toEqual([]);
    socket.opened();
    expect(screen.calls).toEqual(['take true', 'focus']);
    expect(shell.now()).toMatchObject({ at: 'open', opened: true, endsAt: Date.now() + 60 * MINUTE, idleAt: Date.now() + 15 * MINUTE });
    socket.show('hello');
    expect(screen.written).toEqual(['hello']);
    socket.say({ type: 'ended', reason: 'exited' });
    expect(screen.calls.at(-1)).toBe('take false');
    expect(shell.now()).toMatchObject({ at: 'ended', opened: true, end: endOf('exited') });
    expect(onEnd).toHaveBeenCalledExactlyOnceWith(endOf('exited'), true);
    // What was drawn stays: only the page takes the screen away.
    expect(screen.calls).not.toContain('dispose');
  });

  it('says when it did not open', () => {
    const { shell, socket, onEnd } = start();
    socket.accept();
    socket.say({ type: 'ended', reason: 'not-opened', problem: 'factor', factor: 'code' });
    expect(shell.now()).toMatchObject({ at: 'ended', opened: false });
    expect(onEnd).toHaveBeenCalledExactlyOnceWith({ ...endOf('not-opened'), problem: 'factor', factor: 'code' }, false);
  });

  it('asks before the tab is closed only while it is open', () => {
    const { shell, socket } = start();
    expect(asksBeforeUnload()).toBe(false);
    socket.accept();
    socket.opened();
    expect(asksBeforeUnload()).toBe(true);
    shell.end();
    expect(asksBeforeUnload()).toBe(false);
  });

  it('ends with its page, which hears nothing of it any more', () => {
    const { shell, socket, screen, onEnd } = open();
    const heard = vi.fn();
    shell.subscribe(heard);
    shell.dispose();
    expect(socket.closed).toBe(true);
    expect(screen.calls.at(-1)).toBe('dispose');
    expect(onEnd).not.toHaveBeenCalled();
    expect(heard).not.toHaveBeenCalled();
    expect(asksBeforeUnload()).toBe(false);
    press();
    vi.advanceTimersByTime(60 * MINUTE);
    expect(heard).not.toHaveBeenCalled();
  });
});

describe('the clocks of a shell', () => {
  it('warn before the idle limit, and a key takes the warning away', () => {
    const { shell, socket } = open();
    vi.advanceTimersByTime(12 * MINUTE);
    expect(shell.now().warning).toBeNull();
    vi.advanceTimersByTime(1 * MINUTE + 1000);
    expect(shell.now().warning).toBe('idle');
    press();
    expect(socket.messages('active')).toHaveLength(1);
    expect(shell.now()).toMatchObject({ warning: null, idleAt: Date.now() + 15 * MINUTE });
  });

  it('do not begin anew with what the server sends, or with what the terminal answers by itself', () => {
    const { shell, socket, screen } = open();
    const { idleAt } = shell.now();
    for (let i = 0; i < 13 * 60; i++) {
      vi.advanceTimersByTime(1000);
      socket.show('output');
      screen.person().onData('\x1b[1;1R');
    }
    vi.advanceTimersByTime(1000);
    expect(shell.now()).toMatchObject({ warning: 'idle', idleAt });
    expect(socket.messages('active')).toEqual([]);
  });

  it.each(['pointerdown', 'keydown', 'touchstart', 'wheel', 'paste', 'drop'])('begin anew with a person: %s', (event) => {
    const { socket } = open();
    vi.advanceTimersByTime(MINUTE);
    const e = new Event(event, { bubbles: true });
    document.body.dispatchEvent(e);
    expect(socket.messages('active')).toHaveLength(1);
  });

  it('warn before the end, which a key does not move', () => {
    const { shell } = open({ minutes: 60, idleSeconds: 7200 });
    vi.advanceTimersByTime(60 * MINUTE - END_WARNING_MS - 2000);
    expect(shell.now().warning).toBeNull();
    vi.advanceTimersByTime(3000);
    press();
    expect(shell.now().warning).toBe('end');
  });

  it('name what comes first', () => {
    const { shell } = open({ minutes: 14, idleSeconds: 900 });
    vi.advanceTimersByTime(13 * MINUTE + 30_000);
    expect(shell.now().warning).toBe('end');
    const second = open({ minutes: 16, idleSeconds: 900 }).shell;
    vi.advanceTimersByTime(14 * MINUTE);
    expect(second.now().warning).toBe('idle');
  });

  it('warn no earlier than halfway through a short terminal', () => {
    const { shell } = open({ minutes: 5, idleSeconds: 7200 });
    vi.advanceTimersByTime(2 * MINUTE);
    expect(shell.now().warning).toBeNull();
    vi.advanceTimersByTime(MINUTE);
    expect(shell.now().warning).toBe('end');
  });

  it('say nothing of an end that this computer’s clock has past', () => {
    const { shell } = open({ minutes: -30 });
    vi.advanceTimersByTime(2000);
    expect(shell.now()).toMatchObject({ at: 'open', warning: null });
  });

  it('go on where the tab slept, and end a terminal whose end meshi could not tell', () => {
    const { shell, socket, onEnd } = open();
    vi.setSystemTime(Date.now() + 14 * MINUTE);
    document.dispatchEvent(new Event('visibilitychange'));
    expect(shell.now().warning).toBe('idle');
    vi.setSystemTime(Date.now() + 60 * MINUTE);
    document.dispatchEvent(new Event('visibilitychange'));
    expect(shell.now()).toMatchObject({ at: 'ended', end: endOf('cut') });
    expect(onEnd).toHaveBeenCalledTimes(1);
    expect(socket.closed).toBe(true);
  });

  it('move with more time', () => {
    const { shell, socket } = open({ minutes: 60, idleSeconds: 7200 });
    vi.advanceTimersByTime(56 * MINUTE);
    expect(shell.now().warning).toBe('end');
    shell.extend('another-ticket');
    expect(shell.now().extending).toBe(true);
    expect(socket.messages('extend')).toEqual([{ type: 'extend', ticket: 'another-ticket' }]);
    socket.opened({ minutes: 60 });
    expect(shell.now()).toMatchObject({ extending: false, warning: null, endsAt: Date.now() + 60 * MINUTE });
    socket.say({ type: 'not-extended', factor: 'code', message: 'Too old.' });
    expect(shell.now().notExtended).toEqual({ type: 'not-extended', factor: 'code', message: 'Too old.' });
  });
});

describe('a connection that says nothing', () => {
  /** An open shell whose connection broke without a word. */
  function broken(reach: () => Promise<boolean>) {
    const s = open({}, { reach });
    s.socket.silent = true;
    return s;
  }
  const seconds = (n: number) => vi.advanceTimersByTimeAsync(n * 1000);
  const GIVEN_UP = endOf('cut', 'Nothing came from meshi any more, so this page gave the connection up.');

  it('may be a program that shows nothing: meshi answers, and nothing is said', async () => {
    const { shell, socket, screen, reach } = open();
    screen.person().onData('q');
    await seconds(SILENCE_MS / 1000 + 1);
    expect(socket.messages('ping')).toHaveLength(1);
    await seconds(40);
    // Not asked again and again: the key has its answer.
    expect(socket.messages('ping')).toHaveLength(1);
    await seconds(300);
    expect(socket.messages('ping').length).toBeLessThanOrEqual(1 + 300_000 / QUIET_MS);
    expect(reach).not.toHaveBeenCalled();
    expect(shell.now()).toMatchObject({ at: 'open', unreachable: false });
  });

  it('is not asked while something comes', async () => {
    const { socket, screen } = open();
    for (let i = 0; i < 120; i++) {
      screen.person().onData('k');
      socket.show('k');
      await seconds(1);
    }
    expect(socket.messages('ping')).toEqual([]);
  });

  it('ends half a minute after a key where meshi itself is there: that connection is dead', async () => {
    const { shell, socket, screen, onEnd } = broken(() => Promise.resolve(true));
    screen.person().onData('l');
    await seconds((SILENCE_MS + SIGN_MS) / 1000 + 1);
    // The person learns it before they type much more.
    expect(shell.now()).toMatchObject({ at: 'open', unreachable: true });
    await seconds((SILENCE_MS + SIGN_MS) / 1000 + 1);
    expect(shell.now()).toMatchObject({ at: 'ended', end: GIVEN_UP });
    expect(onEnd).toHaveBeenCalledTimes(1);
    expect(socket.closed).toBe(true);
  });

  it('ends without a key too', async () => {
    const { shell } = broken(() => Promise.resolve(true));
    await seconds((2 * (QUIET_MS + SIGN_MS)) / 1000 + 3);
    expect(shell.now()).toMatchObject({ at: 'ended', end: GIVEN_UP });
  });

  // The pauses after which both sides send again double: what was lost at the start
  // comes as late after the network is back as it was away.
  it.each([14, 30, 40, 70])('goes on where the network was away for %i seconds, and the answer comes as late again', async (away) => {
    let up = false;
    const { shell, socket, screen } = broken(() => Promise.resolve(up));
    screen.person().onData('l');
    await seconds(away);
    up = true;
    await seconds(away - 1);
    expect(shell.now()).toMatchObject({ at: 'open', unreachable: true });
    socket.show('l');
    socket.silent = false;
    await seconds(120);
    expect(shell.now()).toMatchObject({ at: 'open', unreachable: false });
  });

  it('is not waited for longer than meshi itself waits', async () => {
    let up = false;
    const { shell, screen } = broken(() => Promise.resolve(up));
    screen.person().onData('l');
    await seconds(100);
    up = true;
    await seconds((GIVEN_UP_MS - 100_000) / 1000 - 1);
    expect(shell.now().at).toBe('open');
    await seconds(2);
    expect(shell.now()).toMatchObject({ at: 'ended', end: GIVEN_UP });
  });

  it('ends soon where the computer slept for longer than that', async () => {
    const { shell } = broken(() => Promise.resolve(true));
    vi.setSystemTime(Date.now() + 10 * MINUTE);
    await seconds((SIGN_MS + LOST_MS) / 1000 + 3);
    expect(shell.now()).toMatchObject({ at: 'ended', end: GIVEN_UP });
  });

  it('waits for the network where nothing gets through to meshi, and goes on when it is back', async () => {
    let up = false;
    const reach = vi.fn(() => Promise.resolve(up));
    const { shell, socket, screen } = broken(reach);
    screen.person().onData('l');
    await seconds(120);
    expect(shell.now()).toMatchObject({ at: 'open', unreachable: true });
    // One at a time, and not each second.
    expect(reach.mock.calls.length).toBeGreaterThan(5);
    expect(reach.mock.calls.length).toBeLessThan(25);
    up = true;
    await seconds(7);
    expect(shell.now().at).toBe('open');
    socket.show('l');
    await seconds(1);
    expect(shell.now()).toMatchObject({ at: 'open', unreachable: false });
    socket.silent = false;
    await seconds(120);
    expect(shell.now()).toMatchObject({ at: 'open', unreachable: false });
  });

  it('does not wait for a request that has no answer either', async () => {
    const reach = vi.fn(() => new Promise<boolean>(() => undefined));
    const { shell, screen } = broken(reach);
    screen.person().onData('l');
    await seconds(60);
    expect(reach).toHaveBeenCalledTimes(1);
    expect(shell.now().unreachable).toBe(true);
  });

  it('is looked at when the tab is seen again: its clock may have slept', () => {
    const { socket } = open();
    vi.setSystemTime(Date.now() + 5 * MINUTE);
    document.dispatchEvent(new Event('visibilitychange'));
    expect(socket.messages('ping')).toHaveLength(1);
  });
});

describe('a paste that waits for the person', () => {
  it('goes to the server only with their word, and only once', () => {
    const { shell, socket, screen } = open();
    screen.person().onQuestion('ls\nreboot');
    expect(shell.now().question).toBe('ls\nreboot');
    expect(socket.typed()).toBe('');
    shell.answer(false);
    expect(shell.now().question).toBeNull();
    shell.answer(true);
    expect(socket.typed()).toBe('');
    screen.person().onQuestion('ls\n');
    shell.answer(true);
    shell.answer(true);
    expect(socket.typed()).toBe('ls\n');
  });

  it('is gone with the end', () => {
    const { shell, socket, screen } = open();
    screen.person().onQuestion('ls\nreboot');
    socket.say({ type: 'ended', reason: 'host-changed' });
    expect(shell.now().question).toBeNull();
    shell.answer(true);
    expect(socket.typed()).toBe('');
  });
});
