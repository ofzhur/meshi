// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Server-sent events read with fetch (EventSource cannot send the
// Authorization and X-Meshi-CSRF headers): a parser of the
// text/event-stream format and a reader of one stream.

import { ApiError, toApiError } from './client';

export interface SSEMessage {
  /** The event name; "message" when the stream gave none. */
  event: string;
  /** The data lines joined with "\n". */
  data: string;
  /** The last event ID seen, "" when none. */
  id: string;
}

/**
 * An incremental parser of the event-stream format (HTML Living Standard,
 * "Interpreting an event stream"): feed it chunks as they arrive, in any
 * split, and it returns the complete events.
 */
export class SSEParser {
  private buffer = '';
  private event = '';
  private data: string[] = [];
  private hasData = false;
  private lastId = '';
  /** The retry interval the stream asked for, in ms; null when none. */
  retry: number | null = null;

  /** Parses a chunk; returns the events it completed. */
  feed(chunk: string): SSEMessage[] {
    this.buffer += chunk;
    const out: SSEMessage[] = [];
    for (;;) {
      const m = /\r\n|\r|\n/.exec(this.buffer);
      if (!m) break;
      // A lone \r at the end may be the first half of \r\n: wait for more.
      if (m[0] === '\r' && m.index === this.buffer.length - 1) break;
      const line = this.buffer.slice(0, m.index);
      this.buffer = this.buffer.slice(m.index + m[0].length);
      const msg = this.line(line);
      if (msg) out.push(msg);
    }
    return out;
  }

  /** Ends the stream: an event that was not terminated by a blank line is dropped, as the standard says. */
  end(): SSEMessage[] {
    if (this.buffer.endsWith('\r')) {
      const out = this.feed('\n');
      this.buffer = '';
      return out;
    }
    this.buffer = '';
    this.reset();
    return [];
  }

  private reset() {
    this.event = '';
    this.data = [];
    this.hasData = false;
  }

  private line(line: string): SSEMessage | null {
    if (line === '') {
      // Dispatch.
      if (!this.hasData) {
        this.reset();
        return null;
      }
      const msg: SSEMessage = { event: this.event || 'message', data: this.data.join('\n'), id: this.lastId };
      this.reset();
      return msg;
    }
    if (line.startsWith(':')) return null; // a comment, e.g. ": keepalive"
    const colon = line.indexOf(':');
    let field = line;
    let value = '';
    if (colon >= 0) {
      field = line.slice(0, colon);
      value = line.slice(colon + 1);
      if (value.startsWith(' ')) value = value.slice(1);
    }
    switch (field) {
      case 'event':
        this.event = value;
        break;
      case 'data':
        this.data.push(value);
        this.hasData = true;
        break;
      case 'id':
        if (!value.includes('\0')) this.lastId = value;
        break;
      case 'retry':
        if (/^\d+$/.test(value)) this.retry = Number(value);
        break;
      default:
      // Unknown fields are ignored.
    }
    return null;
  }
}

export interface StreamOptions {
  url: string;
  headers: Record<string, string>;
  signal: AbortSignal;
  /** Called once the server accepted the stream (2xx, event-stream). */
  onOpen?: () => void;
  onMessage: (msg: SSEMessage) => void;
  /** Called on every chunk read, keepalive comments included. */
  onActivity?: () => void;
  fetchImpl?: typeof fetch | undefined;
}

/**
 * Reads one event stream until it ends, with the session cookie of
 * meshi's origin and the headers given. Resolves when the server closes
 * it or the signal aborts; rejects with an ApiError for an error answer
 * (401, 429 and 503 included, with reason and Retry-After) or a broken
 * connection.
 */
export async function readEventStream(opts: StreamOptions): Promise<void> {
  const f = opts.fetchImpl ?? ((input: RequestInfo | URL, init?: RequestInit) => fetch(input, init));
  const res = await f(opts.url, {
    headers: { Accept: 'text/event-stream', ...opts.headers },
    signal: opts.signal,
    cache: 'no-store',
    credentials: 'same-origin',
  });
  if (!res.ok) {
    throw toApiError(res.status, res.statusText, await res.text().catch(() => ''), res.headers);
  }
  const type = res.headers.get('Content-Type') ?? '';
  if (!type.includes('text/event-stream') || !res.body) {
    throw new ApiError(res.status, 'bad_response', `the event stream answered ${type || 'no content type'}`);
  }
  opts.onOpen?.();
  const parser = new SSEParser();
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      opts.onActivity?.();
      for (const msg of parser.feed(decoder.decode(value, { stream: true }))) opts.onMessage(msg);
    }
    for (const msg of parser.feed(decoder.decode())) opts.onMessage(msg);
    for (const msg of parser.end()) opts.onMessage(msg);
  } finally {
    reader.releaseLock();
  }
}
