// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// One terminal's WebSocket, from the first message to the last one. It keeps to
// what meshi wants of a page (docs/api.md, "A terminal on a host"): it says what
// was drawn, holds back what is typed until meshi took what is on its way, and
// sends nothing before the shell is there and nothing after the end.

import { CUT, endOf, NO_CONNECTION, readMessage, type End, type NotExtended, type Opened, type OpenRequest, type Size } from './protocol';

/**
 * How much of what is typed may be on its way. What was given to the browser gets
 * to the server even after End, so it is little. meshi says each 32 KiB what it
 * took: with less than that and a frame, a key could be sent in two halves or wait.
 */
export const TYPED_WINDOW = 48 << 10;
/** One frame of what is typed. */
export const TYPED_FRAME = 16 << 10;
/**
 * How much may wait here for that. A person gets nowhere near: a server that asks
 * the terminal questions without end, and takes no answer, does.
 */
export const MAX_WAITING = 4 << 20;
/** A person's key is told at most this often. */
export const ACTIVE_EVERY_MS = 30_000;
/** A size is told at most this often: a window that is dragged has hundreds. */
export const RESIZE_EVERY_MS = 100;
/** How long the browser may take to connect, and meshi to answer: it waits 20 seconds for a server's login. */
export const CONNECT_MS = 20_000;
export const ANSWER_MS = 60_000;

/** What is used of a WebSocket; tests have one of their own. */
export type Socket = Pick<WebSocket, 'binaryType' | 'send' | 'close' | 'onopen' | 'onmessage' | 'onclose'>;

export interface ConnectionOptions {
  url: string;
  request: OpenRequest;
  size: Size;
  makeSocket?: ((url: string) => Socket) | undefined;
  /** The shell is there, or its end moved. */
  onOpened: (o: Opened) => void;
  /** What the shell shows: drawn is to be called once the screen has it. */
  onOutput: (data: Uint8Array, drawn: () => void) => void;
  onNotExtended: (m: NotExtended) => void;
  /** Once, whatever ends it. */
  onEnd: (end: End) => void;
}

type State = 'connecting' | 'asked' | 'open' | 'over';

export class Connection {
  private state: State = 'connecting';
  private readonly o: ConnectionOptions;
  private socket: Socket | null = null;
  private timer: ReturnType<typeof setTimeout> | undefined;
  /** What is typed and not sent yet, and how much meshi has not taken of what was sent. */
  private waiting: Uint8Array[] = [];
  private waitingBytes = 0;
  private onItsWay = 0;
  /** Drawn, and not told yet. */
  private drawnBytes = 0;
  /** The size meshi knows, and the one to tell. */
  private told: Size;
  private size: Size;
  private resizeTimer: ReturnType<typeof setTimeout> | undefined;
  private lastActive = 0;
  /** When something came from meshi last, be it only the answer to ping. */
  heardAt = 0;

  constructor(o: ConnectionOptions) {
    this.o = o;
    this.told = o.size;
    this.size = o.size;
    try {
      this.socket = (o.makeSocket ?? ((url) => new WebSocket(url)))(o.url);
    } catch {
      this.timer = setTimeout(() => this.finish(endOf(NO_CONNECTION)), 0);
      return;
    }
    const socket = this.socket;
    socket.binaryType = 'arraybuffer';
    this.timer = setTimeout(() => this.finish(endOf(NO_CONNECTION)), CONNECT_MS);
    socket.onopen = () => {
      if (this.state !== 'connecting') return;
      this.state = 'asked';
      clearTimeout(this.timer);
      this.timer = setTimeout(() => this.finish(endOf(CUT)), ANSWER_MS);
      this.told = this.size;
      this.say({ type: 'open', ...o.request, ...this.size });
    };
    socket.onmessage = (e: MessageEvent) => this.hear(e.data);
    socket.onclose = () => this.finish(endOf(this.state === 'connecting' ? NO_CONNECTION : CUT));
  }

  /** What a person typed or pasted, or the terminal answers by itself. */
  type(text: string): void {
    this.queue(new TextEncoder().encode(text));
  }

  /** The same, one byte for each character: reports of the mouse in the old form. */
  typeBytes(text: string): void {
    this.queue(Uint8Array.from(text, (c) => c.charCodeAt(0) & 0xff));
  }

  /** The terminal on the screen has this size now. */
  resize(size: Size): void {
    this.size = size;
    this.resizeTimer ??= setTimeout(() => {
      this.resizeTimer = undefined;
      this.tellSize();
    }, RESIZE_EVERY_MS);
  }

  /** A person pressed a key or used the mouse. Says whether meshi was told: then the time without a key begins anew. */
  active(now: number = Date.now()): boolean {
    if (this.state !== 'open' || now - this.lastActive < ACTIVE_EVERY_MS) return false;
    this.lastActive = now;
    this.say({ type: 'active' });
    return true;
  }

  /** Asks for more time, with a proof of the second factor. */
  extend(ticket: string): void {
    if (this.state === 'open') this.say({ type: 'extend', ticket });
  }

  /** Asks meshi for a sign of life: the browser shows the page none of the WebSocket's own. */
  ping(): void {
    if (this.state === 'open') this.say({ type: 'ping' });
  }

  /** The person ends it; so does a page that goes. */
  close(end: End): void {
    this.finish(end);
  }

  private hear(data: unknown): void {
    if (this.state === 'over') return;
    this.heardAt = Date.now();
    if (data instanceof ArrayBuffer) {
      if (this.state === 'open') this.o.onOutput(new Uint8Array(data), () => this.drawn(data.byteLength));
      return;
    }
    const m = typeof data === 'string' ? readMessage(data) : null;
    switch (m?.type) {
      case 'opened':
        if (this.state === 'asked') {
          clearTimeout(this.timer);
          this.state = 'open';
          this.lastActive = Date.now(); // opening it was a person's doing
          this.tellSize();
        }
        this.o.onOpened(m);
        return;
      case 'typed':
        this.onItsWay = Math.max(0, this.onItsWay - m.bytes);
        this.sendTyped();
        return;
      case 'not-extended':
        this.o.onNotExtended(m);
        return;
      case 'ended':
        // So meshi says that this page did not answer it any more: the person closed nothing.
        this.finish(m.end.reason === 'closed' && m.end.message === '' ? endOf(CUT) : m.end);
    }
  }

  private queue(bytes: Uint8Array): void {
    if (this.state !== 'open' || bytes.length === 0) return;
    if (this.waitingBytes + bytes.length > MAX_WAITING) {
      this.finish(endOf('closed', 'The server takes nothing any more of what is sent to it, so this page ended the terminal.'));
      return;
    }
    this.waiting.push(bytes);
    this.waitingBytes += bytes.length;
    this.sendTyped();
  }

  /** What waits goes out in few frames: a server can ask for a hundred thousand answers of some bytes. */
  private sendTyped(): void {
    while (this.state === 'open' && this.waitingBytes > 0 && this.onItsWay < TYPED_WINDOW) {
      const frame = new Uint8Array(Math.min(this.waitingBytes, TYPED_FRAME, TYPED_WINDOW - this.onItsWay));
      let at = 0;
      let whole = 0;
      for (const bytes of this.waiting) {
        const piece = bytes.subarray(0, frame.length - at);
        frame.set(piece, at);
        at += piece.length;
        if (piece.length < bytes.length) {
          this.waiting[whole] = bytes.subarray(piece.length);
          break;
        }
        whole++;
      }
      this.waiting.splice(0, whole);
      this.waitingBytes -= frame.length;
      this.onItsWay += frame.length;
      this.socket?.send(frame);
    }
  }

  private drawn(bytes: number): void {
    if (this.drawnBytes === 0) {
      // The screen draws many pieces at a time: one message for all of them.
      queueMicrotask(() => {
        const n = this.drawnBytes;
        this.drawnBytes = 0;
        if (this.state === 'open') this.say({ type: 'shown', bytes: n });
      });
    }
    this.drawnBytes += bytes;
  }

  private tellSize(): void {
    if (this.state !== 'open' || (this.size.cols === this.told.cols && this.size.rows === this.told.rows)) return;
    this.told = this.size;
    this.say({ type: 'resize', ...this.size });
  }

  private say(message: Record<string, unknown>): void {
    this.socket?.send(JSON.stringify(message));
  }

  private finish(end: End): void {
    if (this.state === 'over') return;
    this.state = 'over';
    clearTimeout(this.timer);
    clearTimeout(this.resizeTimer);
    this.waiting = [];
    this.waitingBytes = 0;
    const socket = this.socket;
    if (socket) {
      socket.onopen = socket.onmessage = socket.onclose = null;
      try {
        socket.close();
      } catch {
        // It was never there.
      }
    }
    this.o.onEnd(end);
  }
}
