// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { QueryClient, QueryObserver } from '@tanstack/react-query';
import { waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { accounts, hosts, ONE_STEP, rescue } from '../test/fixtures';
import { ApiClient } from './client';
import { qk } from './keys';
import { applyAccountEvent, applyHostEvent, backoffMs, changesAccountCounts, LiveConnection } from './live';
import type { LiveMode } from './live-context';
import { recordOperation, toHost } from './queries';
import type { AccountList, Host, HostDetail, HostList, Operation } from './types';

function setup() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const all = hosts();
  const list: HostList = { items: all.map(toHost), total: all.length };
  qc.setQueryData(qk.hosts({ namespace: '' }), list);
  const detail = all.find((h) => h.name === 'robot-main-2345678') as HostDetail;
  qc.setQueryData(qk.host(detail.namespace, detail.name), detail);
  return { qc, list, detail };
}

function op(state: Operation['state']): Operation {
  return {
    ...ONE_STEP,
    id: 'op-9',
    action: 'inspect',
    state,
    message: '',
    requestedBy: 'admin',
    requestedAt: '2026-12-12T10:59:00Z',
    startedAt: null,
    finishedAt: null,
  };
}

const listOf = (qc: QueryClient) => qc.getQueryData<HostList>(qk.hosts({ namespace: '' }));
const isInvalid = (qc: QueryClient, key: readonly unknown[]) => qc.getQueryState(key)?.isInvalidated ?? false;

describe('applyHostEvent', () => {
  it('replaces the host in the lists and merges it into its detail', () => {
    const { qc, detail } = setup();
    const changed: Host = { ...toHost(detail), maintenance: true, power: 'off' };
    applyHostEvent(qc, { type: 'MODIFIED', object: changed });

    const inList = listOf(qc)?.items.find((h) => h.name === detail.name);
    expect(inList).toMatchObject({ maintenance: true, power: 'off' });
    const d = qc.getQueryData<HostDetail>(qk.host(detail.namespace, detail.name));
    expect(d).toMatchObject({ maintenance: true, power: 'off' });
    // What only the detail has stays.
    expect(d?.details).toEqual(detail.details);
    expect(isInvalid(qc, qk.host(detail.namespace, detail.name))).toBe(false);
  });

  it('reads the detail again when the provider details or the hardware changed', () => {
    const { qc, detail } = setup();
    applyHostEvent(qc, { type: 'MODIFIED', object: { ...toHost(detail), detailsUpdated: '2026-12-12T11:00:00Z' } });
    expect(isInvalid(qc, qk.host(detail.namespace, detail.name))).toBe(true);
  });

  it('reads the detail again when an operation finished', () => {
    const { qc, detail } = setup();
    const object: Host = {
      ...toHost(detail),
      lastOperation: op('Succeeded'),
    };
    applyHostEvent(qc, { type: 'MODIFIED', object });
    expect(isInvalid(qc, qk.host(detail.namespace, detail.name))).toBe(true);
  });

  it('leaves a running operation to the event stream', () => {
    const { qc, detail } = setup();
    const object: Host = {
      ...toHost(detail),
      lastOperation: op('Running'),
    };
    applyHostEvent(qc, { type: 'MODIFIED', object });
    expect(isInvalid(qc, qk.host(detail.namespace, detail.name))).toBe(false);
    expect(qc.getQueryData<HostDetail>(qk.host(detail.namespace, detail.name))?.lastOperation?.state).toBe('Running');
  });

  it.each<[string, Partial<Host>, boolean]>([
    ['began in steps', { lastOperation: { ...op('Running'), action: 'install', step: 'rescue', stepIndex: 1, stepCount: 5 } }, true],
    ['the address changed', { ipv4: '192.0.2.99' }, true],
    ['the server waits in the rescue system', { rescue: rescue({ state: 'Ready' }) }, true],
    ['the power changed', { power: 'off' }, false],
  ])('reads the detail again when a terminal may find another server, or none: %s', (_, change, again) => {
    const { qc, detail } = setup();
    applyHostEvent(qc, { type: 'MODIFIED', object: { ...toHost(detail), ...change } });
    expect(isInvalid(qc, qk.host(detail.namespace, detail.name))).toBe(again);
  });

  it('takes a deleted host out of the lists', () => {
    const { qc, list, detail } = setup();
    applyHostEvent(qc, { type: 'DELETED', object: toHost(detail) });
    const after = listOf(qc);
    expect(after?.items.map((h) => h.name)).not.toContain(detail.name);
    expect(after?.total).toBe(list.total - 1);
    expect(isInvalid(qc, qk.host(detail.namespace, detail.name))).toBe(true);
  });

  it('reads the detail again when an event comes while the detail is being read', async () => {
    const { qc, detail } = setup();
    const key = qk.host(detail.namespace, detail.name);
    // The server state: the event's change happens after the first read.
    let server: HostDetail = detail;
    const answers: ((d: HostDetail) => void)[] = [];
    const queryFn = vi.fn(() => new Promise<HostDetail>((resolve) => answers.push(resolve)));
    const observer = new QueryObserver(qc, { queryKey: key, queryFn, staleTime: Infinity });
    const unsubscribe = observer.subscribe(() => {});
    try {
      void qc.refetchQueries({ queryKey: key });
      const before = server; // read before the change
      server = { ...detail, maintenance: true };
      applyHostEvent(qc, { type: 'MODIFIED', object: toHost(server) });
      answers[0]?.(before);
      answers[1]?.(server);
      await waitFor(() => expect(qc.getQueryState(key)?.fetchStatus).toBe('idle'));
      expect(qc.getQueryData<HostDetail>(key)?.maintenance).toBe(true);
    } finally {
      unsubscribe();
    }
  });

  it('keeps an operation this page requested while events still show the previous one', () => {
    const { qc, detail } = setup();
    const key = qk.host(detail.namespace, detail.name);
    const requested: Operation = { ...op('Pending'), action: 'reboot' };
    recordOperation(qc, detail, requested);
    // An event of a change from before the request: the host still has its previous operation.
    applyHostEvent(qc, { type: 'MODIFIED', object: { ...toHost(detail), lastOperation: null } });
    expect(qc.getQueryData<HostDetail>(key)?.lastOperation).toEqual(requested);
    expect(listOf(qc)?.items.find((h) => h.name === detail.name)?.lastOperation).toEqual(requested);
    // The host controller takes it up.
    applyHostEvent(qc, { type: 'MODIFIED', object: { ...toHost(detail), lastOperation: { ...requested, state: 'Running' } } });
    expect(qc.getQueryData<HostDetail>(key)?.lastOperation?.state).toBe('Running');
  });

  it('reads the detail again when the history grew', () => {
    const { qc, detail } = setup();
    const key = qk.host(detail.namespace, detail.name);
    // Maintenance: the phase changed with the spec's event, which this page stored.
    qc.setQueryData<HostDetail>(key, { ...detail, maintenance: true, phase: 'Maintenance' });
    const spec: Host = { ...toHost(detail), maintenance: true, phase: 'Maintenance' };
    applyHostEvent(qc, { type: 'MODIFIED', object: spec });
    expect(isInvalid(qc, key)).toBe(false);
    // The host controller's entry comes in a later event that changes historyAt only.
    applyHostEvent(qc, { type: 'MODIFIED', object: { ...spec, historyAt: '2026-12-12T11:00:00Z' } });
    expect(isInvalid(qc, key)).toBe(true);
  });

  it('takes an archived host out of the hosts lists, and a restored one out of the archive', () => {
    const { qc, list, detail } = setup();
    const archive = qk.hosts({ namespace: '', phase: ['Archived'] });
    qc.setQueryData<HostList>(archive, { items: [], total: 0 });
    const archived: Host = { ...toHost(detail), phase: 'Archived' };
    applyHostEvent(qc, { type: 'MODIFIED', object: archived });
    expect(listOf(qc)?.items.map((h) => h.name)).not.toContain(detail.name);
    expect(listOf(qc)?.total).toBe(list.total - 1);
    // A new phase is a new history entry: the detail is read again.
    expect(isInvalid(qc, qk.host(detail.namespace, detail.name))).toBe(true);

    qc.setQueryData<HostList>(archive, { items: [archived], total: 1 });
    applyHostEvent(qc, { type: 'MODIFIED', object: { ...archived, phase: 'Available' } });
    expect(qc.getQueryData<HostList>(archive)).toEqual({ items: [], total: 0 });
  });

  it('ignores hosts that are not in a list', () => {
    const { qc, list } = setup();
    const stranger: Host = { ...list.items[0]!, name: 'cloud-main-49999999' };
    applyHostEvent(qc, { type: 'ADDED', object: stranger });
    expect(listOf(qc)).toEqual(list);
  });
});

describe('changesAccountCounts', () => {
  const waiting = { state: 'waiting', message: 'the server is off', arrival: '' } as const;

  it('says when an event changes whether its account counts the host', () => {
    const { qc, detail } = setup();
    const host = toHost(detail);
    expect(changesAccountCounts(qc, { type: 'MODIFIED', object: { ...host, power: 'off' } })).toBe(false);
    const pending: Host = { ...host, phase: 'Pending', acquisition: waiting };
    expect(changesAccountCounts(qc, { type: 'MODIFIED', object: pending })).toBe(true);

    applyHostEvent(qc, { type: 'MODIFIED', object: pending });
    expect(changesAccountCounts(qc, { type: 'MODIFIED', object: { ...pending, acquisition: { state: 'inProgress', message: '', arrival: '' } } })).toBe(false);
    // The listing no longer has it: kept by that, not by its acquisition.
    expect(changesAccountCounts(qc, { type: 'MODIFIED', object: { ...pending, phase: 'Missing' } })).toBe(true);
    expect(changesAccountCounts(qc, { type: 'DELETED', object: pending })).toBe(true);
  });

  it('says when an event changes where its server is, seen from the rescue system', () => {
    const { qc, detail } = setup();
    const waits: Host = { ...toHost(detail), rescue: rescue() };
    expect(changesAccountCounts(qc, { type: 'MODIFIED', object: waits })).toBe(true);
    applyHostEvent(qc, { type: 'MODIFIED', object: waits });
    // The rescue system let meshi in once more: that is no news for the account.
    expect(changesAccountCounts(qc, { type: 'MODIFIED', object: { ...waits, rescue: rescue({ readyAt: '2026-12-12T10:20:00Z' }) } })).toBe(false);
    expect(changesAccountCounts(qc, { type: 'MODIFIED', object: { ...waits, rescue: rescue({ state: 'NoAnswer' }) } })).toBe(true);
    expect(changesAccountCounts(qc, { type: 'DELETED', object: waits })).toBe(true);
  });

  it('cannot say of a host no list has: it may', () => {
    const { qc, detail } = setup();
    expect(changesAccountCounts(qc, { type: 'MODIFIED', object: { ...toHost(detail), name: 'robot-main-9' } })).toBe(true);
  });
});

describe('applyAccountEvent', () => {
  it('replaces and removes accounts in the cached lists', () => {
    const qc = new QueryClient();
    const items = accounts();
    qc.setQueryData<AccountList>(qk.accounts(''), { items });
    const first = items[0]!;
    applyAccountEvent(qc, { type: 'MODIFIED', object: { ...first, paused: true } });
    expect(qc.getQueryData<AccountList>(qk.accounts(''))?.items[0]?.paused).toBe(true);
    applyAccountEvent(qc, { type: 'DELETED', object: first });
    expect(qc.getQueryData<AccountList>(qk.accounts(''))?.items).toHaveLength(items.length - 1);
  });
});

describe('backoffMs', () => {
  it('doubles from one second up to thirty, with jitter on top', () => {
    const none = () => 0;
    expect([1, 2, 3, 4, 5, 6, 7, 10].map((n) => backoffMs(n, none))).toEqual([
      1000, 2000, 4000, 8000, 16000, 30000, 30000, 30000,
    ]);
    expect(backoffMs(1, () => 0.999)).toBe(1499);
  });
});

function streamResponse(chunks: string[], status = 200): Response {
  const enc = new TextEncoder();
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const c of chunks) controller.enqueue(enc.encode(c));
      // Left open: a live stream does not end.
    },
  });
  return new Response(body, { status, headers: { 'Content-Type': 'text/event-stream' } });
}

describe('LiveConnection', () => {
  let conn: LiveConnection | null = null;
  afterEach(() => conn?.stop());

  it('goes live on ready, refetches, and applies host events', async () => {
    const { qc, detail } = setup();
    const modes: LiveMode[] = [];
    const changed: Host = { ...toHost(detail), description: 'rack 4' };
    const fetchImpl = vi.fn<typeof fetch>(() =>
      Promise.resolve(
        streamResponse([
          'event: ready\ndata: {}\n\n',
          ': keepalive\n\n',
          `event: host\ndata: ${JSON.stringify({ type: 'MODIFIED', object: changed })}\n\n`,
        ]),
      ),
    );
    const client = new ApiClient({ token: 'vitest-admin-token-for-the-mock-api-only', onUnauthorized: () => {}, fetchImpl });
    conn = new LiveConnection({
      client,
      queryClient: qc,
      onMode: (m) => modes.push(m),
      onUnauthorized: () => {},
      fetchImpl,
      refreshDelayMs: 10,
    });
    conn.start();
    await waitFor(() => expect(modes).toContain('live'));
    await waitFor(() =>
      expect(listOf(qc)?.items.find((h) => h.name === detail.name)?.description).toBe('rack 4'),
    );
    const [url, init] = fetchImpl.mock.calls[0]!;
    expect(url).toBe('/api/v1/events');
    expect(new Headers(init?.headers).get('Authorization')).toBe('Bearer vitest-admin-token-for-the-mock-api-only');
    expect(new Headers(init?.headers).get('X-Meshi-CSRF')).toBe('1');
  });

  it('sends no Authorization with a session cookie', async () => {
    const fetchImpl = vi.fn<typeof fetch>(() => Promise.resolve(streamResponse(['event: ready\ndata: {}\n\n'])));
    const client = new ApiClient({ token: null, fetchImpl });
    const modes: LiveMode[] = [];
    conn = new LiveConnection({ client, queryClient: new QueryClient(), onMode: (m) => modes.push(m), onUnauthorized: () => {}, fetchImpl });
    conn.start();
    await waitFor(() => expect(modes).toContain('live'));
    const init = fetchImpl.mock.calls[0]![1];
    expect(new Headers(init?.headers).get('Authorization')).toBeNull();
    expect(new Headers(init?.headers).get('X-Meshi-CSRF')).toBe('1');
    expect(init?.credentials).toBe('same-origin');
  });

  it("reads the API's namespaces again when an account is added elsewhere", async () => {
    const qc = new QueryClient();
    qc.setQueryData(['info', 'vitest-admin-token-for-the-mock-api-only'], { namespaces: ['default'] });
    const added = { ...accounts()[0]!, namespace: 'team-b', name: 'cloud-b' };
    const fetchImpl = vi.fn<typeof fetch>(() =>
      Promise.resolve(
        streamResponse(['event: ready\ndata: {}\n\n', `event: account\ndata: ${JSON.stringify({ type: 'ADDED', object: added })}\n\n`]),
      ),
    );
    const client = new ApiClient({ token: 'vitest-admin-token-for-the-mock-api-only', onUnauthorized: () => {}, fetchImpl });
    conn = new LiveConnection({ client, queryClient: qc, onMode: () => {}, onUnauthorized: () => {}, fetchImpl, refreshDelayMs: 10 });
    conn.start();
    await waitFor(() => expect(isInvalid(qc, ['info', 'vitest-admin-token-for-the-mock-api-only'])).toBe(true));
  });

  it("reads the hosts' details again when an account is added or deleted elsewhere", async () => {
    const { qc, detail } = setup();
    const key = qk.host(detail.namespace, detail.name);
    const enc = new TextEncoder();
    let push: (chunk: string) => void = () => {};
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        push = (chunk) => controller.enqueue(enc.encode(chunk));
        push('event: ready\ndata: {}\n\n');
      },
    });
    const fetchImpl = vi.fn<typeof fetch>(() =>
      Promise.resolve(new Response(body, { headers: { 'Content-Type': 'text/event-stream' } })),
    );
    const client = new ApiClient({ token: 'vitest-admin-token-for-the-mock-api-only', onUnauthorized: () => {}, fetchImpl });
    const modes: LiveMode[] = [];
    conn = new LiveConnection({ client, queryClient: qc, onMode: (m) => modes.push(m), onUnauthorized: () => {}, fetchImpl, refreshDelayMs: 10 });
    conn.start();
    await waitFor(() => expect(modes).toContain('live'));
    // What ready asked for has been read again.
    qc.setQueryData(key, detail);
    qc.setQueryData(qk.hosts({ namespace: '' }), listOf(qc));
    const account = accounts().find((a) => a.name === detail.account)!;

    // A changed account leaves the details alone.
    push(`event: account\ndata: ${JSON.stringify({ type: 'MODIFIED', object: account })}\n\n`);
    await waitFor(() => expect(isInvalid(qc, qk.hosts({ namespace: '' }))).toBe(true));
    expect(isInvalid(qc, key)).toBe(false);

    // A deleted one does not: an archived host gets no event of its own.
    push(`event: account\ndata: ${JSON.stringify({ type: 'DELETED', object: account })}\n\n`);
    await waitFor(() => expect(isInvalid(qc, key)).toBe(true));
  });

  it("reads the accounts again when a host's acquisition changes their count", async () => {
    const { qc, detail } = setup();
    const enc = new TextEncoder();
    let push: (chunk: string) => void = () => {};
    const body = new ReadableStream<Uint8Array>({
      start(controller) {
        push = (chunk) => controller.enqueue(enc.encode(chunk));
        push('event: ready\ndata: {}\n\n');
      },
    });
    const fetchImpl = vi.fn<typeof fetch>(() =>
      Promise.resolve(new Response(body, { headers: { 'Content-Type': 'text/event-stream' } })),
    );
    const client = new ApiClient({ token: 'vitest-admin-token-for-the-mock-api-only', onUnauthorized: () => {}, fetchImpl });
    const modes: LiveMode[] = [];
    conn = new LiveConnection({ client, queryClient: qc, onMode: (m) => modes.push(m), onUnauthorized: () => {}, fetchImpl, refreshDelayMs: 10 });
    conn.start();
    await waitFor(() => expect(modes).toContain('live'));
    const list = qk.hosts({ namespace: '' });
    const fresh = () => {
      qc.setQueryData(qk.accounts(''), { items: accounts() });
      qc.setQueryData(list, listOf(qc));
    };

    // Another change of the host leaves the accounts alone.
    fresh();
    const host = toHost(detail);
    push(`event: host\ndata: ${JSON.stringify({ type: 'MODIFIED', object: { ...host, power: 'off' } })}\n\n`);
    await waitFor(() => expect(isInvalid(qc, list)).toBe(true));
    expect(isInvalid(qc, qk.accounts(''))).toBe(false);

    fresh();
    const waiting: Host = { ...host, phase: 'Pending', acquisition: { state: 'waiting', message: '', arrival: '' } };
    push(`event: host\ndata: ${JSON.stringify({ type: 'MODIFIED', object: waiting })}\n\n`);
    await waitFor(() => expect(isInvalid(qc, qk.accounts(''))).toBe(true));
  });

  it('signs out when the stream answers 401, with the reason', async () => {
    const qc = new QueryClient();
    const onUnauthorized = vi.fn();
    const fetchImpl = vi.fn<typeof fetch>(() =>
      Promise.resolve(
        new Response(JSON.stringify({ error: { code: 'session_ended', reason: 'revoked', message: 'Your session was ended.' } }), {
          status: 401,
          headers: { 'Content-Type': 'application/json' },
        }),
      ),
    );
    const client = new ApiClient({ token: 'expired', onUnauthorized: () => {}, fetchImpl });
    conn = new LiveConnection({ client, queryClient: qc, onMode: () => {}, onUnauthorized, fetchImpl });
    conn.start();
    await waitFor(() => expect(onUnauthorized).toHaveBeenCalledOnce());
    expect(onUnauthorized.mock.calls[0]?.[0]).toMatchObject({ code: 'session_ended', reason: 'revoked' });
    expect(fetchImpl).toHaveBeenCalledOnce();
  });

  it('keeps the session on a 503 auth_unavailable and tries again after Retry-After', async () => {
    vi.useFakeTimers();
    try {
      const qc = new QueryClient();
      const onUnauthorized = vi.fn();
      const onUnavailable = vi.fn();
      const modes: LiveMode[] = [];
      let answers = 0;
      const fetchImpl = vi.fn<typeof fetch>(() => {
        answers++;
        if (answers === 1) {
          return Promise.resolve(
            new Response(JSON.stringify({ error: { code: 'auth_unavailable', message: 'later' } }), {
              status: 503,
              headers: { 'Retry-After': '20' },
            }),
          );
        }
        return Promise.resolve(streamResponse(['event: ready\ndata: {}\n\n']));
      });
      const client = new ApiClient({ token: null, fetchImpl });
      conn = new LiveConnection({ client, queryClient: qc, onMode: (m) => modes.push(m), onUnauthorized, onUnavailable, fetchImpl });
      conn.start();
      await vi.advanceTimersByTimeAsync(100);
      expect(onUnavailable).toHaveBeenCalledOnce();
      expect(onUnavailable.mock.calls[0]?.[0]).toMatchObject({ retryAfter: 20 });
      expect(modes).toEqual(['polling']);
      // Not after the first backoff (about a second): after Retry-After.
      await vi.advanceTimersByTimeAsync(5_000);
      expect(fetchImpl).toHaveBeenCalledOnce();
      await vi.advanceTimersByTimeAsync(15_000);
      expect(fetchImpl).toHaveBeenCalledTimes(2);
      await vi.advanceTimersByTimeAsync(10);
      expect(modes).toEqual(['polling', 'live']);
      expect(onUnauthorized).not.toHaveBeenCalled();
    } finally {
      conn?.stop();
      vi.useRealTimers();
    }
  });

  it('leaves no listener behind for the waits between attempts', async () => {
    vi.useFakeTimers();
    try {
      const qc = new QueryClient();
      const fetchImpl = vi.fn<typeof fetch>(() => Promise.reject(new TypeError('Failed to fetch')));
      const client = new ApiClient({ token: 'vitest-admin-token-for-the-mock-api-only', onUnauthorized: () => {}, fetchImpl });
      conn = new LiveConnection({ client, queryClient: qc, onMode: () => {}, onUnauthorized: () => {}, fetchImpl });
      // The connection's own signal, which lives as long as the connection.
      const signal = (conn as unknown as { abort: AbortController }).abort.signal;
      let listeners = 0;
      const add = signal.addEventListener.bind(signal);
      const remove = signal.removeEventListener.bind(signal);
      vi.spyOn(signal, 'addEventListener').mockImplementation((type, listener, options) => {
        if (type === 'abort') listeners++;
        add(type, listener, options);
      });
      vi.spyOn(signal, 'removeEventListener').mockImplementation((type, listener, options) => {
        if (type === 'abort') listeners--;
        remove(type, listener, options);
      });
      conn.start();
      for (let i = 0; i < 6; i++) await vi.advanceTimersByTimeAsync(31_000);
      expect(fetchImpl.mock.calls.length).toBeGreaterThanOrEqual(6);
      // At most the wait in progress.
      expect(listeners).toBeLessThanOrEqual(1);
    } finally {
      conn?.stop();
      vi.useRealTimers();
    }
  });

  it('falls back to polling when the stream fails', async () => {
    const qc = new QueryClient();
    const modes: LiveMode[] = [];
    const fetchImpl = vi.fn<typeof fetch>(() => Promise.reject(new TypeError('Failed to fetch')));
    const client = new ApiClient({ token: 'vitest-admin-token-for-the-mock-api-only', onUnauthorized: () => {}, fetchImpl });
    conn = new LiveConnection({ client, queryClient: qc, onMode: (m) => modes.push(m), onUnauthorized: () => {}, fetchImpl });
    conn.start();
    await waitFor(() => expect(modes).toEqual(['polling']));
  });
});
