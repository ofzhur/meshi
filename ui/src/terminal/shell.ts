// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// A shell on a host, as this page has it: the terminal on the screen, its
// connection, and the clocks that end it. The page shows its state, and gives it
// what a person does outside of the terminal. Each opening is another Shell, with
// a screen and a connection of its own: nothing that belongs to one gets into
// another.

import { ACTIVITY_EVENTS, warningMs } from '../auth/idle';
import { Connection, type ConnectionOptions } from './connection';
import { CUT, endOf, type End, type NotExtended, type OpenRequest } from './protocol';
import type { Screen, ScreenOptions, TouchKey } from './screen';

/** The warning before the end comes this long before it. */
export const END_WARNING_MS = 5 * 60_000;
/** Nothing came for so long after a key, or for so long at all: the page asks meshi for a sign of life. */
export const SILENCE_MS = 10_000;
export const QUIET_MS = 60_000;
/** No answer for so long: the person learns it, and the page looks for meshi with an ordinary request, again and again. */
export const SIGN_MS = 5_000;
/**
 * It found meshi, and this connection has still nothing to say so long after that,
 * and after as long again as it was silent: it is gone. Where the network was away,
 * what waits on both sides is sent again after pauses that double each time, so it
 * can come that late.
 */
export const LOST_MS = 10_000;
/** Silent for so long, a connection is gone for meshi too, which waits up to 100 seconds. */
export const GIVEN_UP_MS = QUIET_MS + 100_000;
/** So long after the idle limit an end that meshi did not tell is one that did not get through. */
const OVERDUE_MS = 60_000;

export interface ShellState {
  at: 'connecting' | 'open' | 'ended';
  /** The shell was there. */
  opened: boolean;
  /** When it ends whatever happens, and when it does without a key, in ms since the epoch; 0 before it is open. */
  endsAt: number;
  idleAt: number;
  /** How long it lasts from its opening, or from the last time it was extended, in ms. */
  lasts: number;
  /** Which of the two is near. */
  warning: 'idle' | 'end' | null;
  end: End | null;
  /** A paste that waits for the person's word. */
  question: string | null;
  /** Ctrl waits for the next key. */
  ctrl: boolean;
  /** meshi gives no sign of life on this connection. */
  unreachable: boolean;
  /** More time was asked for, or refused. */
  extending: boolean;
  notExtended: NotExtended | null;
}

export interface ShellOptions {
  url: string;
  request: OpenRequest;
  label: string;
  fontSize: number;
  createScreen: (el: HTMLElement, o: ScreenOptions) => Screen;
  makeSocket?: ConnectionOptions['makeSocket'];
  /** Whether meshi answers an ordinary request now. */
  reach: () => Promise<boolean>;
  onPaste: ScreenOptions['onPaste'];
  /** It ended, or did not open; not told when the page goes. */
  onEnd: (end: End, opened: boolean) => void;
}

const START: ShellState = {
  at: 'connecting',
  opened: false,
  endsAt: 0,
  idleAt: 0,
  lasts: 0,
  warning: null,
  end: null,
  question: null,
  ctrl: false,
  unreachable: false,
  extending: false,
  notExtended: null,
};

export class Shell {
  private state: ShellState = START;
  private readonly o: ShellOptions;
  private readonly screen: Screen;
  private readonly connection: Connection;
  private readonly listeners = new Set<() => void>();
  private clock: ReturnType<typeof setInterval> | undefined;
  private idleMs = 0;
  /** When the first key was typed after which nothing came; 0 for none. */
  private typedAt = 0;
  /** When meshi was asked for a sign of life, while there is no answer; else 0. */
  private askedAt = 0;
  /** When to look for it with an ordinary request, and when to give this connection up; 0 for not yet. */
  private lookAt = 0;
  private lostAt = 0;
  private gone = false;

  /** Draws into el, and connects. */
  constructor(el: HTMLElement, o: ShellOptions) {
    this.o = o;
    this.screen = o.createScreen(el, {
      label: o.label,
      fontSize: o.fontSize,
      onData: (text) => {
        if (this.typedAt === 0 || this.connection.heardAt > this.typedAt) this.typedAt = Date.now();
        this.connection.type(text);
      },
      onBytes: (text) => this.connection.typeBytes(text),
      onSize: (size) => this.connection?.resize(size),
      onQuestion: (question) => this.set({ question }),
      onPaste: o.onPaste,
      onCtrl: (ctrl) => this.set({ ctrl }),
    });
    this.connection = new Connection({
      url: o.url,
      request: o.request,
      size: this.screen.size,
      makeSocket: o.makeSocket,
      onOpened: ({ endsAt, idleMs }) => {
        const first = this.state.at === 'connecting';
        this.idleMs = idleMs;
        this.set({
          at: 'open',
          opened: true,
          endsAt,
          lasts: Math.max(0, endsAt - Date.now()),
          extending: false,
          notExtended: null,
          ...(first ? { idleAt: Date.now() + idleMs } : {}),
        });
        if (first) this.begin();
        this.tick();
      },
      onOutput: (data, drawn) => this.screen.write(data, drawn),
      onNotExtended: (notExtended) => this.set({ extending: false, notExtended }),
      onEnd: (end) => this.ended(end),
    });
  }

  /** For useSyncExternalStore. */
  readonly now = (): ShellState => this.state;
  readonly subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  /** The person ends it. */
  end(): void {
    this.connection.close(endOf('closed'));
  }

  /** The page goes. */
  dispose(): void {
    this.gone = true;
    this.listeners.clear();
    this.end();
    this.screen.dispose();
  }

  extend(ticket: string): void {
    if (this.state.at !== 'open') return;
    this.set({ extending: true, notExtended: null });
    this.connection.extend(ticket);
  }

  /** The person's word on the paste that waits. */
  answer(paste: boolean): void {
    const text = this.state.question;
    this.set({ question: null });
    if (paste && text !== null) this.screen.paste(text);
  }

  press(key: TouchKey): void {
    this.screen.press(key);
  }

  ctrl(waits: boolean): void {
    this.screen.ctrl(waits);
  }

  focus(): void {
    if (this.state.at === 'open') this.screen.focus();
  }

  private begin(): void {
    this.screen.take(true);
    this.screen.focus();
    for (const e of ACTIVITY_EVENTS) window.addEventListener(e, this.onPerson, { capture: true, passive: true });
    for (const e of ['paste', 'drop']) window.addEventListener(e, this.onPerson, true);
    window.addEventListener('beforeunload', this.onUnload);
    document.addEventListener('visibilitychange', this.tick);
    this.clock = setInterval(this.tick, 1000);
  }

  private ended(end: End): void {
    clearInterval(this.clock);
    for (const e of ACTIVITY_EVENTS) window.removeEventListener(e, this.onPerson, true);
    for (const e of ['paste', 'drop']) window.removeEventListener(e, this.onPerson, true);
    window.removeEventListener('beforeunload', this.onUnload);
    document.removeEventListener('visibilitychange', this.tick);
    this.screen.take(false);
    this.set({ at: 'ended', end, warning: null, question: null, ctrl: false, unreachable: false, extending: false, notExtended: null });
    if (!this.gone) this.o.onEnd(end, this.state.opened);
  }

  /** A key, the mouse, a finger or a paste, and nothing that a server can bring about. */
  private readonly onPerson = (): void => {
    if (!this.connection.active()) return;
    this.set({ idleAt: Date.now() + this.idleMs });
    this.tick();
  };

  private readonly onUnload = (e: BeforeUnloadEvent): void => {
    e.preventDefault();
    // Browsers from before 2024 ask only with this.
    e.returnValue = true;
  };

  /** Looks at the clocks: each second, and when the tab is on the screen again, whose clock may have slept. */
  private readonly tick = (): void => {
    if (this.state.at !== 'open') return;
    const now = Date.now();
    const { endsAt, idleAt, lasts } = this.state;
    if (now > idleAt + OVERDUE_MS) {
      this.connection.close(endOf(CUT));
      return;
    }
    const idle = idleAt - now <= warningMs(this.idleMs);
    // A clock that is wrong by more than the terminal lasts says nothing about its end.
    const end = lasts > 0 && endsAt - now <= Math.min(END_WARNING_MS, lasts / 2);
    this.set({ warning: idle && (!end || idleAt < endsAt) ? 'idle' : end ? 'end' : null });
    this.lookForMeshi(now);
  };

  /**
   * A connection can break without a word: the browser goes on as if it were there,
   * for many minutes. Not every program answers a key, so only meshi's own answer
   * says whether the shell is silent or the way to it is gone.
   */
  private lookForMeshi(now: number): void {
    const { heardAt } = this.connection;
    if (heardAt > this.typedAt) this.typedAt = 0;
    if (heardAt >= this.askedAt) {
      this.askedAt = this.lostAt = 0;
      this.set({ unreachable: false });
      if (this.typedAt === 0 ? now - heardAt < QUIET_MS : now - this.typedAt < SILENCE_MS) return;
      this.askedAt = now;
      this.lookAt = now + SIGN_MS;
      this.connection.ping();
      return;
    }
    if (this.lostAt !== 0 && now >= this.lostAt) {
      this.connection.close(endOf(CUT, 'Nothing came from meshi any more, so this page gave the connection up.'));
      return;
    }
    if (now < this.lookAt) return;
    this.set({ unreachable: true });
    this.lookAt = Infinity;
    void this.o.reach().then((reached) => {
      const at = Date.now();
      if (reached) this.lostAt = Math.max(at + LOST_MS, Math.min(at + (at - heardAt), heardAt + GIVEN_UP_MS));
      else this.lookAt = at + SIGN_MS;
    });
  }

  private set(change: Partial<ShellState>): void {
    if (Object.entries(change).every(([k, v]) => this.state[k as keyof ShellState] === v)) return;
    this.state = { ...this.state, ...change };
    for (const l of this.listeners) l();
  }
}
