// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Live updates: the API's event stream feeds the query caches; when it
// fails the views poll while it reconnects with backoff.

import type { QueryClient } from '@tanstack/react-query';
import { countsNotAcquired } from '../lib/acquisition';
import { stepsActive } from '../lib/status';
import { ApiError, isAuthUnavailable, isUnauthorized, retryAfterMs, type ApiClient } from './client';
import { qk } from './keys';
import type { LiveMode } from './live-context';
import {
  forgetRequestedOperation,
  invalidateAccountOfHosts,
  invalidateNamespaces,
  placeHost,
  withRequestedOperation,
} from './queries';
import { readEventStream, type SSEMessage } from './sse';
import type { Account, AccountList, Host, HostDetail, HostList, WatchEvent } from './types';

const sameObject = (a: { namespace: string; name: string }, b: { namespace: string; name: string }) =>
  a.namespace === b.namespace && a.name === b.name;

/**
 * Applies a host event to the caches: the host replaces its copy in every
 * cached list and in its detail; a deleted host leaves the lists, and so
 * does a host in a phase a list does not show (archived, restored).
 * Whether a changed host still matches a list's other filters is the
 * server's to say: the caller refetches the lists soon after
 * (scheduleRefresh).
 */
export function applyHostEvent(qc: QueryClient, ev: WatchEvent<Host>): void {
  if (ev.type === 'DELETED') forgetRequestedOperation(qc, ev.object);
  const host = ev.type === 'DELETED' ? ev.object : withRequestedOperation(qc, ev.object);
  if (ev.type === 'DELETED') {
    qc.setQueriesData<HostList>({ queryKey: qk.hostsAll }, (old) => {
      if (!old) return old;
      const i = old.items.findIndex((h) => sameObject(h, host));
      if (i < 0) return old;
      return { items: old.items.filter((_, j) => j !== i), total: Math.max(0, old.total - 1) };
    });
  } else {
    placeHost(qc, host);
  }

  const key = qk.host(host.namespace, host.name);
  if (ev.type === 'DELETED') {
    void qc.invalidateQueries({ queryKey: key });
    return;
  }
  const old = qc.getQueryData<HostDetail>(key);
  if (!old) return;
  // A read of the detail under way may have started before this change:
  // its answer would overwrite the event. Read again instead.
  const reading = qc.getQueryState(key)?.fetchStatus === 'fetching';
  qc.setQueryData<HostDetail>(key, { ...old, ...host });
  // What only the detail has (provider details, inspection, history)
  // changes with a refresh, an inspection or a new history entry: read
  // it again then. A phase that follows the spec (maintenance, the
  // archive) changes with the spec's event; its history entry comes with
  // a later one that changes historyAt only.
  const opChanged =
    old.lastOperation?.id !== host.lastOperation?.id || old.lastOperation?.state !== host.lastOperation?.state;
  if (
    reading ||
    old.detailsUpdated !== host.detailsUpdated ||
    old.hardware?.collectedAt !== host.hardware?.collectedAt ||
    old.account !== host.account ||
    old.phase !== host.phase ||
    old.historyAt !== host.historyAt ||
    // Whether a terminal can open, and where: ssh is only in the detail.
    old.ipv4 !== host.ipv4 ||
    old.rescue?.state !== host.rescue?.state ||
    stepsActive(old.lastOperation) !== stepsActive(host.lastOperation) ||
    (opChanged && host.lastOperation && !['Pending', 'Running'].includes(host.lastOperation.state))
  ) {
    void qc.invalidateQueries({ queryKey: key });
  }
}

/** What the counts of an account go by, of one host: its acquisition, and where its server is, seen from the rescue system. */
function countedAs(host: Host): string {
  const gone = host.phase === 'Archived' || host.phase === 'Missing';
  // (an archived server may still let an old key in)
  return [countsNotAcquired(host), gone, host.rescue?.state, host.rescue?.runs].join(' ');
}

/**
 * Whether a host event may change what its account says of its hosts (how
 * many their acquisition keeps from being Available, where their servers are,
 * which of them an old key opens): accounts carry those counts, and a host's
 * change sends no account event. To be asked before the event is applied; a
 * host no cache has may have changed.
 */
export function changesAccountCounts(qc: QueryClient, ev: WatchEvent<Host>): boolean {
  const { namespace, name } = ev.object;
  const before =
    qc.getQueryData<HostDetail>(qk.host(namespace, name)) ??
    qc
      .getQueriesData<HostList>({ queryKey: qk.hostsAll })
      .flatMap(([, list]) => list?.items ?? [])
      .find((h) => sameObject(h, ev.object));
  if (!before) return true;
  return ev.type === 'DELETED' ? countsNotAcquired(before) || before.rescue !== null : countedAs(before) !== countedAs(ev.object);
}

/** Applies an account event to the cached account lists. */
export function applyAccountEvent(qc: QueryClient, ev: WatchEvent<Account>): void {
  const acct = ev.object;
  qc.setQueriesData<AccountList>({ queryKey: qk.accountsAll }, (old) => {
    if (!old) return old;
    const i = old.items.findIndex((a) => sameObject(a, acct));
    if (ev.type === 'DELETED') {
      return i < 0 ? old : { items: old.items.filter((_, j) => j !== i) };
    }
    if (i >= 0) {
      const items = old.items.slice();
      items[i] = acct;
      return { items };
    }
    return old;
  });
}

export interface LiveConnectionOptions {
  client: ApiClient;
  queryClient: QueryClient;
  onMode: (mode: LiveMode) => void;
  /** The stream answered 401: the session or token no longer holds. The connection stops. */
  onUnauthorized: (err: ApiError) => void;
  /**
   * The stream answered 503 auth_unavailable: meshi cannot check sign-ins
   * right now. The session stays; the connection tries again after
   * Retry-After.
   */
  onUnavailable?: (err: ApiError) => void;
  fetchImpl?: typeof fetch;
  /** Quiet time before lists are fetched again after events. */
  refreshDelayMs?: number;
  /** A stream silent for this long is dead (the API sends a keepalive every 25 s). */
  idleTimeoutMs?: number;
}

/** The backoff before reconnect attempt n (1-based): 1 s, 2 s, 4 s … 30 s, with jitter. */
export function backoffMs(attempt: number, random: () => number = Math.random): number {
  const base = Math.min(30_000, 1000 * 2 ** Math.max(0, attempt - 1));
  return base + Math.floor(random() * 500);
}

/** One event stream with reconnects. */
export class LiveConnection {
  private readonly opts: LiveConnectionOptions;
  private readonly abort = new AbortController();
  private refreshTimer: ReturnType<typeof setTimeout> | null = null;
  private refreshFirst = 0;
  private accountsDirty = false;
  private countsDirty = false;
  private mode: LiveMode = 'connecting';

  constructor(opts: LiveConnectionOptions) {
    this.opts = opts;
  }

  start(): void {
    void this.loop();
  }

  stop(): void {
    this.abort.abort();
    if (this.refreshTimer) clearTimeout(this.refreshTimer);
  }

  private setMode(mode: LiveMode) {
    if (mode === this.mode) return;
    this.mode = mode;
    this.opts.onMode(mode);
  }

  private async loop(): Promise<void> {
    const { client } = this.opts;
    let attempt = 0;
    while (!this.abort.signal.aborted) {
      let waitAtLeast = 0;
      const conn = new AbortController();
      const onStop = () => conn.abort();
      this.abort.signal.addEventListener('abort', onStop);
      let idle: ReturnType<typeof setTimeout> | null = null;
      const headers = client.authHeaders('/events');
      const touch = () => {
        if (idle) clearTimeout(idle);
        idle = setTimeout(() => conn.abort(), this.opts.idleTimeoutMs ?? 60_000);
      };
      try {
        touch();
        await readEventStream({
          url: `${client.baseUrl}/events`,
          headers,
          signal: conn.signal,
          fetchImpl: this.opts.fetchImpl,
          onActivity: touch,
          onMessage: (m) => {
            if (m.event === 'ready') attempt = 0;
            this.handle(m);
          },
        });
      } catch (err) {
        if (this.abort.signal.aborted) return;
        // Another tab knows the page value: connect again with it.
        if (await client.anotherPage(err, '/events', headers)) continue;
        if (this.abort.signal.aborted) return;
        if (isUnauthorized(err)) {
          this.opts.onUnauthorized(err as ApiError);
          return;
        }
        if (isAuthUnavailable(err)) this.opts.onUnavailable?.(err as ApiError);
        // A 429 (too many streams) or 503 says when to come back.
        if (err instanceof ApiError && err.retryAfter !== null) waitAtLeast = retryAfterMs(err);
      } finally {
        if (idle) clearTimeout(idle);
        this.abort.signal.removeEventListener('abort', onStop);
      }
      if (this.abort.signal.aborted) return;
      this.setMode('polling');
      attempt++;
      await this.sleep(Math.max(backoffMs(attempt), waitAtLeast));
    }
  }

  private sleep(ms: number): Promise<void> {
    const signal = this.abort.signal;
    return new Promise((resolve) => {
      const onAbort = () => {
        clearTimeout(t);
        resolve();
      };
      const t = setTimeout(() => {
        // The signal lives as long as the connection: leave nothing on it.
        signal.removeEventListener('abort', onAbort);
        resolve();
      }, ms);
      signal.addEventListener('abort', onAbort, { once: true });
    });
  }

  private handle(m: SSEMessage) {
    const qc = this.opts.queryClient;
    switch (m.event) {
      case 'ready':
        // Whatever changed before the stream: fetch the lists again.
        this.setMode('live');
        void qc.invalidateQueries({ queryKey: qk.hostsAll });
        void qc.invalidateQueries({ queryKey: qk.summaryAll });
        void qc.invalidateQueries({ queryKey: qk.accountsAll });
        void qc.invalidateQueries({ queryKey: qk.hostAll });
        break;
      case 'host': {
        const ev = parse<WatchEvent<Host>>(m.data);
        if (!ev) return;
        this.countsDirty ||= changesAccountCounts(qc, ev);
        applyHostEvent(qc, ev);
        this.scheduleRefresh(false);
        break;
      }
      case 'account': {
        const ev = parse<WatchEvent<Account>>(m.data);
        if (!ev) return;
        applyAccountEvent(qc, ev);
        this.scheduleRefresh(ev.type !== 'MODIFIED');
        break;
      }
    }
  }

  /**
   * Fetches the lists and the summary again once events stop for a
   * moment (at most every 5 s during a burst, such as a sync).
   */
  private scheduleRefresh(accounts: boolean) {
    this.accountsDirty ||= accounts;
    const now = Date.now();
    if (!this.refreshTimer) this.refreshFirst = now;
    else clearTimeout(this.refreshTimer);
    const delay = this.opts.refreshDelayMs ?? 1500;
    const wait = Math.max(0, Math.min(delay, this.refreshFirst + 5000 - now));
    this.refreshTimer = setTimeout(() => {
      this.refreshTimer = null;
      const qc = this.opts.queryClient;
      void qc.invalidateQueries({ queryKey: qk.hostsAll });
      void qc.invalidateQueries({ queryKey: qk.summaryAll });
      if (this.accountsDirty || this.countsDirty) void qc.invalidateQueries({ queryKey: qk.accountsAll });
      if (this.accountsDirty) {
        // An account added or deleted elsewhere: its namespace may be new or
        // gone, and its hosts' details say whether it exists.
        void invalidateAccountOfHosts(qc);
        void invalidateNamespaces(qc);
      }
      this.accountsDirty = false;
      this.countsDirty = false;
    }, wait);
  }
}

function parse<T>(data: string): T | null {
  try {
    return JSON.parse(data) as T;
  } catch {
    return null;
  }
}
