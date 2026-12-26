// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The page value of a local user's session on an http address. The browser
// sends meshi's cookie to every program of the same host name, on any port;
// so meshi gives the page a value beside it, which other addresses and ports
// cannot read, and answers only with both. With https there is none.

import type { PageValueKeeper } from '../api/client';

/** sessionStorage: the page value of this tab's session. */
export const PAGE_KEY = 'meshi.page';
export const PAGE_CHANNEL = 'meshi.page';
/** The steps of a local sign-in: each has a value of its own, for the next. */
const STEPS = '/auth/login/';
/** How long a tab waits for another one that knows the value. */
export const ASK_MS = 500;
/** When no tab answered, none is asked again for so long. */
const QUIET_MS = 5_000;

/** What the tabs of one address tell each other. */
type PageMessage =
  /** A tab without the value asks for it. */
  | { type: 'wanted' }
  /** The answer of a tab that has it. */
  | { type: 'known'; value: string }
  /** A new session, or the same person's session made anew: every tab uses its value from now on. */
  | { type: 'new'; value: string };

function isPageMessage(v: unknown): v is PageMessage {
  if (typeof v !== 'object' || v === null) return false;
  const m = v as { type?: unknown; value?: unknown };
  return m.type === 'wanted' || ((m.type === 'known' || m.type === 'new') && typeof m.value === 'string' && m.value !== '');
}

function stored(): string | null {
  try {
    return window.sessionStorage.getItem(PAGE_KEY);
  } catch {
    return null;
  }
}

function store(value: string | null): void {
  try {
    if (value) window.sessionStorage.setItem(PAGE_KEY, value);
    else window.sessionStorage.removeItem(PAGE_KEY);
  } catch {
    // Storage is off: the value lasts until the page reloads.
  }
}

/** Keeps the page value of this tab, and shares it with the other tabs of the same address and port. */
export class PageValues implements PageValueKeeper {
  private session: string | null = stored();
  /** The value of the sign-in step this tab is at; no other tab goes on with it. */
  private step: string | null = null;
  private channel: BroadcastChannel | null = null;
  /** Values meshi refused: a tab that sleeps may still offer one. */
  private readonly refused = new Set<string>();
  private asking: Promise<string | null> | null = null;
  private onKnown: ((value: string) => void) | null = null;
  private quietUntil = 0;

  /** Starts to talk to the other tabs; without a BroadcastChannel each tab signs in for itself. */
  open(): void {
    if (this.channel || typeof BroadcastChannel === 'undefined') return;
    try {
      this.channel = new BroadcastChannel(PAGE_CHANNEL);
    } catch {
      return;
    }
    this.channel.onmessage = (e: MessageEvent) => {
      if (isPageMessage(e.data)) this.hear(e.data);
    };
  }

  close(): void {
    this.channel?.close();
    this.channel = null;
  }

  /** Says whether this tab has the value of a session. */
  has(): boolean {
    return this.session !== null;
  }

  valueFor(path: string): string | null {
    return path.startsWith(STEPS) ? this.step : this.session;
  }

  keep(path: string, value: string, answer: unknown): void {
    if (path.startsWith(STEPS) && (answer as { next?: unknown } | null | undefined)?.next !== 'done') {
      this.step = value;
      return;
    }
    this.step = null;
    this.set(value);
    this.post({ type: 'new', value });
  }

  /** Forgets the value: the session is over. */
  forget(): void {
    this.step = null;
    this.set(null);
  }

  async another(path: string, refused: string | null): Promise<string | null> {
    if (path.startsWith(STEPS)) return null;
    if (refused !== null) {
      this.refused.add(refused);
      if (this.session === refused) this.set(null);
    }
    // Another tab told this one meanwhile.
    if (this.session !== null) return this.session;
    if (Date.now() < this.quietUntil) return null;
    this.asking ??= this.ask().then((value) => {
      this.asking = null;
      if (value === null) this.quietUntil = Date.now() + QUIET_MS;
      return value;
    });
    return this.asking;
  }

  private ask(): Promise<string | null> {
    if (!this.channel) return Promise.resolve(null);
    return new Promise((resolve) => {
      const done = (value: string | null) => {
        clearTimeout(timer);
        this.onKnown = null;
        resolve(value);
      };
      const timer = setTimeout(() => done(null), ASK_MS);
      this.onKnown = (value) => {
        this.set(value);
        done(value);
      };
      this.post({ type: 'wanted' });
    });
  }

  private hear(m: PageMessage): void {
    if (m.type === 'wanted') {
      if (this.session !== null) this.post({ type: 'known', value: this.session });
      return;
    }
    if (this.refused.has(m.value)) return;
    if (this.onKnown) this.onKnown(m.value);
    else if (m.type === 'new') this.set(m.value);
  }

  private set(value: string | null): void {
    this.session = value;
    store(value);
  }

  private post(m: PageMessage): void {
    try {
      this.channel?.postMessage(m);
    } catch {
      // Closed: the page is going away.
    }
  }
}
