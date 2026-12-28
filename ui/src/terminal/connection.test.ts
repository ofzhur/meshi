// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { FakeSocket } from '../test/mockTerminal';
import {
  ACTIVE_EVERY_MS,
  ANSWER_MS,
  CONNECT_MS,
  Connection,
  MAX_WAITING,
  RESIZE_EVERY_MS,
  TYPED_FRAME,
  TYPED_WINDOW,
  type ConnectionOptions,
} from './connection';
import { endOf, type End } from './protocol';

const REQUEST = { login: 'root 22 SHA256:example', looked: true, confirm: 'worker-07', ticket: 'example-ticket', page: 'example-page' };

/** A connection with a socket that the test answers. */
function connect(over: Partial<ConnectionOptions> = {}) {
  let socket: FakeSocket | undefined;
  const ends: End[] = [];
  const output: { data: string; drawn: () => void }[] = [];
  const onOpened = vi.fn();
  const onNotExtended = vi.fn();
  const connection = new Connection({
    url: 'wss://meshi.example.com/api/v1/hosts/default/worker-07/terminal',
    request: REQUEST,
    size: { cols: 80, rows: 24 },
    makeSocket: (url) => (socket = new FakeSocket(url)),
    onOpened,
    onOutput: (data, drawn) => output.push({ data: new TextDecoder().decode(data), drawn }),
    onNotExtended,
    onEnd: (end) => ends.push(end),
    ...over,
  });
  return { connection, socket: socket!, ends, output, onOpened, onNotExtended };
}

/** One whose shell is there. */
function shell(over: Partial<ConnectionOptions> = {}) {
  const c = connect(over);
  c.socket.accept();
  c.socket.opened();
  c.socket.sent.length = 0;
  return c;
}

const microtasks = () => vi.advanceTimersByTimeAsync(0);

beforeEach(() => vi.useFakeTimers({ now: Date.UTC(2026, 11, 12, 10) }));
afterEach(() => vi.useRealTimers());

describe('the connection of a terminal', () => {
  it('begins with one message, which has what the person agreed to and the size', () => {
    const { connection, socket } = connect();
    expect(socket.url).not.toContain('ticket');
    connection.resize({ cols: 132, rows: 40 });
    connection.type('too early');
    expect(socket.sent).toEqual([]);
    socket.accept();
    expect(socket.messages()).toEqual([{ type: 'open', ...REQUEST, cols: 132, rows: 40 }]);
    expect(socket.binaryType).toBe('arraybuffer');
  });

  it('sends what is typed only while the shell is there: not before it, and nothing after the end', () => {
    const { connection, socket, ends } = connect();
    socket.accept();
    connection.type('password that was meant for the code');
    connection.extend('t');
    connection.active();
    expect(socket.typed()).toBe('');
    socket.opened();
    connection.type('uptime\r');
    expect(socket.typed()).toBe('uptime\r');
    socket.say({ type: 'ended', reason: 'exited' });
    const before = socket.sent.length;
    connection.type('rm -rf /\r');
    connection.typeBytes('x');
    connection.resize({ cols: 10, rows: 10 });
    connection.extend('t');
    connection.active(Date.now() + 10 * ACTIVE_EVERY_MS);
    vi.advanceTimersByTime(60_000);
    expect(socket.sent).toHaveLength(before);
    expect(socket.closed).toBe(true);
    expect(ends).toEqual([endOf('exited')]);
  });

  it('forgets what waited to be sent when it ends', () => {
    const { connection, socket } = shell();
    connection.type('x'.repeat(TYPED_WINDOW + 10));
    connection.close(endOf('closed'));
    const before = socket.sent.length;
    socket.say({ type: 'typed', bytes: TYPED_WINDOW });
    expect(socket.sent).toHaveLength(before);
  });

  it('has given little of a long paste to the browser, which sends that after the end too', () => {
    const { connection, socket } = shell();
    connection.type('x'.repeat(200_000));
    socket.say({ type: 'typed', bytes: 32 << 10 });
    connection.close(endOf('closed'));
    expect(socket.typed().length - (32 << 10)).toBeLessThanOrEqual(48 << 10);
  });

  it('sends a key whole, whatever meshi took and has not told yet', () => {
    const { connection, socket } = shell();
    // It tells each 32 KiB, so it may have taken all of this.
    connection.type('x'.repeat((32 << 10) - 1));
    connection.type('\x1b[A');
    expect([...socket.sent.at(-1)!]).toEqual([0x1b, 0x5b, 0x41]);
  });

  it('sends what waited in few frames, however many answers it is', () => {
    const { connection, socket } = shell();
    for (let i = 0; i < 100_000; i++) connection.type(`\x1b[${i % 10}R`);
    const before = socket.sent.length;
    socket.say({ type: 'typed', bytes: 32 << 10 });
    expect(socket.sent.length - before).toBeLessThanOrEqual(3);
    expect(socket.typed()).toBe(Array.from({ length: 100_000 }, (_, i) => `\x1b[${i % 10}R`).join('').slice(0, (48 + 32) << 10));
  });

  it('has no more than the window on its way, and loses and doubles nothing', () => {
    const { connection, socket } = shell();
    const text = Array.from({ length: 70_000 }, (_, i) => `${i} `).join('');
    expect(text.length).toBeGreaterThan(TYPED_WINDOW);
    // The key before it: no whole number of frames fills the rest of the window.
    connection.type(text.charAt(0));
    connection.type(text.slice(1));
    connection.type('and a key\r');
    expect(socket.typed()).toHaveLength(TYPED_WINDOW);
    for (const s of socket.sent) expect(s.length).toBeLessThanOrEqual(TYPED_FRAME);
    let taken = 0;
    while (taken < text.length + 10) {
      const step = Math.min(32 << 10, socket.typed().length - taken);
      expect(step).toBeGreaterThan(0);
      taken += step;
      socket.say({ type: 'typed', bytes: step });
      expect(socket.typed().length - taken).toBeLessThanOrEqual(TYPED_WINDOW);
    }
    expect(socket.typed()).toBe(`${text}and a key\r`);
  });

  it('ends a terminal that takes nothing, before this page holds much for it', () => {
    const { connection, socket, ends } = shell();
    const piece = 'x'.repeat(1 << 20);
    for (let i = 0; i < 4; i++) connection.type(piece);
    expect(ends).toEqual([]);
    connection.type(piece);
    expect(ends).toHaveLength(1);
    expect(ends[0]).toMatchObject({ reason: 'closed', message: expect.stringContaining('takes nothing any more') as string });
    expect(socket.closed).toBe(true);
    expect(MAX_WAITING).toBeGreaterThan(1 << 20);
  });

  it('sends letters as UTF-8, and the old reports of the mouse as bytes', () => {
    const { connection, socket } = shell();
    connection.type('ü你');
    connection.typeBytes('\x1b[M \xe9\xff');
    expect(socket.sent.map((s) => [...s])).toEqual([
      [0xc3, 0xbc, 0xe4, 0xbd, 0xa0],
      [0x1b, 0x5b, 0x4d, 0x20, 0xe9, 0xff],
    ]);
  });

  it('says what was drawn once the screen has it, in one message for many pieces', async () => {
    const { socket, output } = shell();
    socket.show('hello ');
    socket.show('Grüße');
    await microtasks();
    expect(output.map((o) => o.data)).toEqual(['hello ', 'Grüße']);
    expect(socket.messages('shown')).toEqual([]);
    for (const o of output) o.drawn();
    await microtasks();
    expect(socket.messages('shown')).toEqual([{ type: 'shown', bytes: 13 }]);
    socket.show('x');
    output[2]?.drawn();
    await microtasks();
    expect(socket.messages('shown')).toEqual([
      { type: 'shown', bytes: 13 },
      { type: 'shown', bytes: 1 },
    ]);
  });

  it('says a size at most ten times a second, the last one always, and none twice', () => {
    const { connection, socket } = shell();
    for (let cols = 81; cols <= 200; cols++) {
      connection.resize({ cols, rows: 24 });
      vi.advanceTimersByTime(5);
    }
    vi.advanceTimersByTime(RESIZE_EVERY_MS);
    const told = socket.messages('resize');
    expect(told.length).toBeLessThanOrEqual(7);
    expect(told.at(-1)).toEqual({ type: 'resize', cols: 200, rows: 24 });
    connection.resize({ cols: 90, rows: 24 });
    connection.resize({ cols: 200, rows: 24 });
    vi.advanceTimersByTime(RESIZE_EVERY_MS);
    expect(socket.messages('resize')).toHaveLength(told.length);
  });

  it('says the size that changed while meshi logged in', () => {
    const { connection, socket } = connect();
    socket.accept();
    connection.resize({ cols: 100, rows: 30 });
    vi.advanceTimersByTime(RESIZE_EVERY_MS);
    expect(socket.messages('resize')).toEqual([]);
    socket.opened();
    expect(socket.messages('resize')).toEqual([{ type: 'resize', cols: 100, rows: 30 }]);
  });

  it('says that a person is there at most every 30 seconds', () => {
    const { connection, socket } = shell();
    expect(connection.active()).toBe(false);
    vi.advanceTimersByTime(ACTIVE_EVERY_MS);
    expect(connection.active()).toBe(true);
    for (let i = 0; i < 29; i++) {
      vi.advanceTimersByTime(1000);
      expect(connection.active()).toBe(false);
    }
    vi.advanceTimersByTime(1000);
    expect(connection.active()).toBe(true);
    expect(socket.messages('active')).toHaveLength(2);
  });

  it('gives a new end, and why there is none', () => {
    const { connection, socket, onOpened, onNotExtended } = shell();
    connection.extend('another-ticket');
    expect(socket.messages()).toEqual([{ type: 'extend', ticket: 'another-ticket' }]);
    socket.say({ type: 'not-extended', factor: 'code', message: 'Too old.' });
    expect(onNotExtended).toHaveBeenCalledWith({ type: 'not-extended', factor: 'code', message: 'Too old.' });
    socket.opened({ minutes: 90 });
    expect(onOpened).toHaveBeenCalledTimes(2);
    expect(onOpened).toHaveBeenLastCalledWith(expect.objectContaining({ endsAt: Date.now() + 90 * 60_000 }));
  });

  it('asks for a sign of life only while the shell is there, and any answer is one', () => {
    const { connection, socket } = connect();
    connection.ping();
    socket.accept();
    connection.ping();
    expect(socket.messages('ping')).toEqual([]);
    socket.opened();
    socket.silent = true;
    vi.advanceTimersByTime(5000);
    connection.ping();
    expect(socket.sent.at(-1)).toBe('{"type":"ping"}');
    expect(connection.heardAt).toBe(Date.now() - 5000);
    socket.say({ type: 'pong' });
    expect(connection.heardAt).toBe(Date.now());
    connection.close(endOf('closed'));
    connection.ping();
    expect(socket.messages('ping')).toHaveLength(1);
  });

  it('does not say that the person ended what meshi ended, since this page did not answer', () => {
    const { socket, ends } = shell();
    socket.say({ type: 'ended', reason: 'closed', message: '' });
    expect(ends).toEqual([endOf('cut')]);
    const second = shell();
    second.socket.say({ type: 'ended', reason: 'closed', message: 'The page sent something that meshi does not know. Reload it.' });
    expect(second.ends).toEqual([endOf('closed', 'The page sent something that meshi does not know. Reload it.')]);
    const third = shell();
    third.connection.close(endOf('closed'));
    expect(third.ends).toEqual([endOf('closed')]);
  });

  it('knows a connection that never came from one that broke', () => {
    const never = connect();
    never.socket.cut();
    expect(never.ends).toEqual([endOf('no-connection')]);
    const asked = connect();
    asked.socket.accept();
    asked.socket.cut();
    expect(asked.ends).toEqual([endOf('cut')]);
    const open = shell();
    open.socket.cut();
    expect(open.ends).toEqual([endOf('cut')]);
  });

  it('waits for no answer for ever', () => {
    const never = connect();
    vi.advanceTimersByTime(CONNECT_MS);
    expect(never.ends).toEqual([endOf('no-connection')]);
    expect(never.socket.closed).toBe(true);
    const asked = connect();
    asked.socket.accept();
    vi.advanceTimersByTime(ANSWER_MS - 1);
    expect(asked.ends).toEqual([]);
    vi.advanceTimersByTime(1);
    expect(asked.ends).toEqual([endOf('cut')]);
    const open = shell();
    vi.advanceTimersByTime(24 * 3600_000);
    expect(open.ends).toEqual([]);
  });

  it('says so where the browser makes no WebSocket at all', () => {
    const { ends } = connect({
      makeSocket: () => {
        throw new Error('blocked');
      },
    });
    expect(ends).toEqual([]);
    vi.advanceTimersByTime(0);
    expect(ends).toEqual([endOf('no-connection')]);
  });

  it('ends once, whatever comes after', () => {
    const { connection, socket, ends, output } = shell();
    const { onclose, onmessage } = socket;
    connection.close(endOf('closed'));
    connection.close(endOf('idle'));
    onclose?.(new Event('close') as CloseEvent);
    onmessage?.(new MessageEvent('message', { data: '{"type":"ended","reason":"idle"}' }));
    onmessage?.({ data: new ArrayBuffer(3) } as MessageEvent);
    expect(ends).toEqual([endOf('closed')]);
    expect(output).toEqual([]);
  });

  it('passes over a message that it does not know, and what is shown before the shell', () => {
    const { socket, ends, output } = connect();
    socket.accept();
    socket.show('x');
    socket.say({ type: 'later' });
    socket.onmessage?.(new MessageEvent('message', { data: 'no json' }));
    expect(ends).toEqual([]);
    expect(output).toEqual([]);
  });
});
