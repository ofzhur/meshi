// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it, vi } from 'vitest';
import { ApiError } from './client';
import { readEventStream, SSEParser, type SSEMessage } from './sse';

function feedAll(chunks: string[]): SSEMessage[] {
  const p = new SSEParser();
  const out: SSEMessage[] = [];
  for (const c of chunks) out.push(...p.feed(c));
  out.push(...p.end());
  return out;
}

describe('SSEParser', () => {
  it('parses the API stream: ready, events, keepalives', () => {
    const text =
      'event: ready\ndata: {}\n\n' +
      ': keepalive\n\n' +
      'event: host\ndata: {"type":"MODIFIED","object":{"name":"robot-main-2345678"}}\n\n' +
      'event: account\ndata: {"type":"DELETED","object":{"name":"old"}}\n\n';
    const msgs = feedAll([text]);
    expect(msgs.map((m) => m.event)).toEqual(['ready', 'host', 'account']);
    expect(JSON.parse(msgs[1]?.data ?? '')).toEqual({ type: 'MODIFIED', object: { name: 'robot-main-2345678' } });
  });

  it('puts events together across any chunk boundaries', () => {
    const text = 'event: host\ndata: {"a":1}\n\nevent: host\ndata: {"a":2}\n\n';
    for (let i = 1; i < text.length; i++) {
      const msgs = feedAll([text.slice(0, i), text.slice(i)]);
      expect(msgs.map((m) => m.data)).toEqual(['{"a":1}', '{"a":2}']);
    }
    // One character at a time.
    expect(feedAll([...text]).length).toBe(2);
  });

  it('takes CRLF, CR and LF line ends, also split between chunks', () => {
    expect(feedAll(['event: a\r\ndata: 1\r\n\r\n']).map((m) => m.data)).toEqual(['1']);
    expect(feedAll(['event: a\rdata: 2\r\r']).map((m) => m.data)).toEqual(['2']);
    expect(feedAll(['event: a\r', '\ndata: 3\r', '\n\r', '\n']).map((m) => [m.event, m.data])).toEqual([['a', '3']]);
  });

  it('joins data lines and defaults the event name', () => {
    const msgs = feedAll(['data: line one\ndata: line two\n\n']);
    expect(msgs).toEqual([{ event: 'message', data: 'line one\nline two', id: '' }]);
  });

  it('keeps the space after the colon only once and reads fields without a value', () => {
    const msgs = feedAll(['data:  two spaces\n\ndata\n\n']);
    expect(msgs.map((m) => m.data)).toEqual([' two spaces', '']);
  });

  it('remembers ids and retry, ignores unknown fields', () => {
    const p = new SSEParser();
    const msgs = p.feed('id: 7\nretry: 3000\nfoo: bar\nevent: x\ndata: y\n\n');
    expect(msgs).toEqual([{ event: 'x', data: 'y', id: '7' }]);
    expect(p.retry).toBe(3000);
  });

  it('dispatches nothing for an event without data or one cut off at the end', () => {
    expect(feedAll(['event: lonely\n\n'])).toEqual([]);
    expect(feedAll(['event: host\ndata: {"partial":'])).toEqual([]);
  });
});

function streamOf(chunks: string[], contentType = 'text/event-stream'): Response {
  const enc = new TextEncoder();
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const c of chunks) controller.enqueue(enc.encode(c));
      controller.close();
    },
  });
  return new Response(body, { status: 200, headers: { 'Content-Type': contentType } });
}

describe('readEventStream', () => {
  it('reads events with the token and reports activity', async () => {
    const fetchImpl = vi.fn((_url: RequestInfo | URL, _init?: RequestInit) =>
      Promise.resolve(streamOf(['event: ready\nda', 'ta: {}\n\n: keepalive\n\n', 'event: host\ndata: {"type":"ADDED"}\n\n'])),
    );
    const got: SSEMessage[] = [];
    const onOpen = vi.fn();
    const onActivity = vi.fn();
    await readEventStream({
      url: '/api/v1/events',
      headers: { Authorization: 'Bearer t0ken' },
      signal: new AbortController().signal,
      fetchImpl: fetchImpl,
      onOpen,
      onActivity,
      onMessage: (m) => got.push(m),
    });
    expect(got.map((m) => m.event)).toEqual(['ready', 'host']);
    expect(onOpen).toHaveBeenCalledOnce();
    expect(onActivity).toHaveBeenCalledTimes(3);
    const init = fetchImpl.mock.calls[0]?.[1];
    expect((init?.headers as Record<string, string>).Authorization).toBe('Bearer t0ken');
    expect((init?.headers as Record<string, string>).Accept).toBe('text/event-stream');
    // The session cookie goes with it, to meshi's own origin only.
    expect(init?.credentials).toBe('same-origin');
  });

  it('gives the reason of a 401 and the Retry-After of a 503', async () => {
    const read = (res: Response) =>
      readEventStream({
        url: '/api/v1/events',
        headers: { 'X-Meshi-CSRF': '1' },
        signal: new AbortController().signal,
        fetchImpl: () => Promise.resolve(res),
        onMessage: () => undefined,
      }).catch((e: unknown) => e);
    const ended = await read(
      new Response(JSON.stringify({ error: { code: 'session_ended', reason: 'revoked', message: 'Your session was ended.' } }), { status: 401 }),
    );
    expect(ended).toMatchObject({ status: 401, code: 'session_ended', reason: 'revoked' });
    const busy = await read(
      new Response(JSON.stringify({ error: { code: 'auth_unavailable', message: 'later' } }), {
        status: 503,
        headers: { 'Retry-After': '30' },
      }),
    );
    expect(busy).toMatchObject({ status: 503, code: 'auth_unavailable', retryAfter: 30 });
  });

  it('rejects with the API error of an error answer', async () => {
    const fetchImpl = () =>
      Promise.resolve(
        new Response(JSON.stringify({ error: { code: 'unauthorized', message: 'missing or unknown bearer token' } }), {
          status: 401,
        }),
      );
    const err = await readEventStream({
      url: '/api/v1/events',
      headers: {},
      signal: new AbortController().signal,
      fetchImpl: fetchImpl,
      onMessage: () => undefined,
    }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).status).toBe(401);
  });

  it('refuses an answer that is not an event stream', async () => {
    const fetchImpl = () => Promise.resolve(streamOf(['<html>'], 'text/html'));
    await expect(
      readEventStream({
        url: '/api/v1/events',
        headers: {},
        signal: new AbortController().signal,
        fetchImpl: fetchImpl,
        onMessage: () => undefined,
      }),
    ).rejects.toThrow(/text\/html/);
  });
});
