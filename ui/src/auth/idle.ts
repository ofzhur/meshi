// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The idle limit of a sign-in session (design 8.5) and how the tabs of a
// browser tell each other about activity and sign-out.

import { isAuthUnavailable, isUnauthorized, retryAfterMs } from '../api/client';
import type { SessionInfo } from '../api/types';

/** The warning comes this long before the idle limit ends the session. */
export const IDLE_WARNING_MS = 2 * 60_000;
/** Activity is posted at most this often while the person uses the page. */
export const ACTIVITY_INTERVAL_MS = 30_000;
/** The idle limit when the session does not tell (meshi's default). */
export const DEFAULT_IDLE_MS = 15 * 60_000;
/** The input that counts as the person using the page: keyboard, mouse and touch. */
export const ACTIVITY_EVENTS = ['keydown', 'pointerdown', 'wheel', 'touchstart'] as const;

/** The session's idle limit in ms: idleExpiresAt minus lastActivityAt. */
export function idleLimitMs(s: Pick<SessionInfo, 'idleExpiresAt' | 'lastActivityAt'>): number {
  const ms = Date.parse(s.idleExpiresAt) - Date.parse(s.lastActivityAt);
  return Number.isFinite(ms) && ms > 0 ? ms : DEFAULT_IDLE_MS;
}

/** When the session ends without activity, in ms since the epoch; NaN when unknown. */
export function idleDeadline(s: Pick<SessionInfo, 'idleExpiresAt'>): number {
  return Date.parse(s.idleExpiresAt);
}

/** How long before the deadline the warning comes: two minutes, or half of a shorter limit. */
export function warningMs(limit: number): number {
  return Math.min(IDLE_WARNING_MS, Math.floor(limit / 2));
}

/** How often a tab asks again while the API cannot answer, or still says the session holds past its time. */
const RECHECK_MS = 15_000;

/** A countdown as minutes and seconds: 105000 -> "1:45". */
export function formatCountdown(ms: number): string {
  const s = Math.max(0, Math.ceil(ms / 1000));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
}

/** What a tab tells the others. */
export type SessionMessage =
  /** The person used meshi at `at` (ms since the epoch): the session's idle time starts again. */
  | { type: 'activity'; at: number }
  /** The person signed out: every tab shows the sign-in page. */
  | { type: 'signed-out' };

export const CHANNEL_NAME = 'meshi.session';

export interface SessionChannel {
  post: (m: SessionMessage) => void;
  close: () => void;
}

function isSessionMessage(v: unknown): v is SessionMessage {
  if (typeof v !== 'object' || v === null) return false;
  const m = v as { type?: unknown; at?: unknown };
  return (m.type === 'activity' && typeof m.at === 'number' && Number.isFinite(m.at)) || m.type === 'signed-out';
}

/**
 * Opens the channel between this browser's tabs of meshi; null where the
 * browser has no BroadcastChannel (each tab then asks the API before it
 * warns).
 */
export function openSessionChannel(onMessage: (m: SessionMessage) => void): SessionChannel | null {
  if (typeof BroadcastChannel === 'undefined') return null;
  let ch: BroadcastChannel;
  try {
    ch = new BroadcastChannel(CHANNEL_NAME);
  } catch {
    return null;
  }
  ch.onmessage = (e: MessageEvent) => {
    if (isSessionMessage(e.data)) onMessage(e.data);
  };
  return {
    post: (m) => {
      try {
        ch.postMessage(m);
      } catch {
        // Closed: the page is going away.
      }
    },
    close: () => ch.close(),
  };
}

export interface IdleWatcherOptions {
  /** When the session ends without activity, as the API said last (ms since the epoch). */
  deadline: number;
  /** The idle limit (ms). */
  limit: number;
  /** POST /api/v1/session/activity: counts as activity. */
  postActivity: () => Promise<unknown>;
  /** GET /api/v1/session: the deadline the API says now. A read, not activity; rejects with the API's error. */
  readDeadline: () => Promise<number>;
  /** Shows the warning, with the time the session ends, or hides it (null). */
  warn: (until: number | null) => void;
  /** The time is up and the API did not answer: sign out here. A 401 does that by itself. */
  expired: () => void;
  /** Tells the other tabs. */
  broadcast?: (m: SessionMessage) => void;
  now?: () => number;
}

export interface IdleWatcher {
  /** The person used the page: activity is posted, at most every 30 seconds. Ignored while the warning shows. */
  input: () => void;
  /** "Stay signed in": posts activity now; rejects with the API's error. */
  stay: () => Promise<void>;
  /** Another tab posted activity at `at`. */
  activityElsewhere: (at: number) => void;
  /** A fresh answer of GET /api/v1/session: its deadline. */
  serverDeadline: (deadline: number) => void;
  /** Looks again now (the tab became visible: its timers may have slept). */
  check: () => void;
  stop: () => void;
}

/**
 * Watches the idle limit of the session for one tab (design 8.5): posts
 * activity while the person works, warns before the limit, and asks the
 * API before it warns, so that a tab nobody looks at does not warn while
 * the person works in another. It never ends the session on its own
 * clock while the API answers: the API's 401 does.
 */
export function createIdleWatcher(o: IdleWatcherOptions): IdleWatcher {
  const now = o.now ?? Date.now;
  const warnBefore = warningMs(o.limit);
  let deadline = o.deadline;
  let lastPost = Number.NEGATIVE_INFINITY;
  let warning: number | null = null;
  let timer: ReturnType<typeof setTimeout> | null = null;
  let checking = false;
  let stopped = false;

  const clear = () => {
    if (timer !== null) clearTimeout(timer);
    timer = null;
  };
  // At most an hour ahead: a timer further out would overflow and fire at once.
  const later = (ms: number) => {
    clear();
    if (!stopped) timer = setTimeout(() => void check(), Math.min(Math.max(0, ms), 3_600_000));
  };
  const setWarning = (until: number | null) => {
    if (warning === until) return;
    warning = until;
    o.warn(until);
  };
  // The next look: at the warning, or, while it shows, at the deadline.
  const schedule = () => {
    if (!Number.isFinite(deadline)) return clear();
    later((warning === null ? deadline - warnBefore : deadline) - now());
  };
  // The deadline moved: activity here or elsewhere, or the API said so.
  const moveTo = (d: number) => {
    if (!Number.isFinite(d)) return;
    deadline = d;
    if (warning !== null) setWarning(d - now() > warnBefore ? null : d);
    schedule();
  };

  async function check(): Promise<void> {
    if (stopped || checking) return;
    if (warning === null && now() < deadline - warnBefore) return schedule();
    checking = true;
    try {
      const d = await o.readDeadline();
      if (stopped) return;
      deadline = d;
      const left = d - now();
      setWarning(left > warnBefore ? null : d);
      // The API still holds a session our clock calls over: ask again soon.
      if (left <= 0) later(RECHECK_MS);
      else schedule();
    } catch (err) {
      if (stopped || isUnauthorized(err)) return;
      if (isAuthUnavailable(err)) {
        later(retryAfterMs(err));
        return;
      }
      // No answer: at the deadline, the session is over all the same.
      if (now() >= deadline) {
        o.expired();
        return;
      }
      setWarning(deadline);
      later(Math.min(RECHECK_MS, deadline - now()));
    } finally {
      checking = false;
    }
  }

  const post = async (at: number) => {
    await o.postActivity();
    if (stopped) return;
    o.broadcast?.({ type: 'activity', at });
    moveTo(Math.max(deadline, at + o.limit));
  };

  schedule();
  return {
    input: () => {
      if (stopped || warning !== null) return;
      const t = now();
      if (t - lastPost < ACTIVITY_INTERVAL_MS) return;
      lastPost = t;
      // A 401 or 503 reaches the AuthProvider through the client.
      post(t).catch(() => undefined);
    },
    stay: () => {
      const t = now();
      lastPost = t;
      return post(t);
    },
    activityElsewhere: (at) => {
      if (!stopped && Number.isFinite(at)) moveTo(Math.max(deadline, at + o.limit));
    },
    serverDeadline: (d) => {
      if (!stopped) moveTo(d);
    },
    check: () => void check(),
    stop: () => {
      stopped = true;
      clear();
    },
  };
}
