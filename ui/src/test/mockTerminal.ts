// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// meshi's part of a terminal on a host for the tests of the page: a WebSocket
// that a test answers, and the login of a host as the API tells it.

import { act } from '@testing-library/react';
import { vi } from 'vitest';
import type { HostSSH } from '../api/types';

/** Host keys of no server. */
export const KEY_A = 'SHA256:AAAAexampleexampleexampleexampleexampleexample';
export const KEY_B = 'SHA256:BBBBexampleexampleexampleexampleexampleexample';

/** A host's login for terminals, confirmed at an earlier one unless over says otherwise. */
export function sshOf(over: Partial<HostSSH> = {}): HostSSH {
  const ssh: HostSSH = {
    user: 'root',
    address: '192.0.2.78',
    port: 22,
    whose: 'account',
    hostKey: KEY_A,
    login: '',
    lookedAt: true,
    terminalProblem: '',
    terminalMessage: '',
    ...over,
  };
  if (over.login === undefined) ssh.login = ssh.hostKey ? `${ssh.user} ${ssh.port} ${ssh.hostKey}` : '';
  if (over.confirmedLogin === undefined) ssh.confirmedLogin = ssh.lookedAt ? ssh.login : '';
  return ssh;
}

interface Message {
  type: string;
  [field: string]: unknown;
}

/** One WebSocket of the page. A test is meshi: it opens it, answers, and reads what the page sent. */
export class FakeSocket {
  binaryType: BinaryType = 'blob';
  onopen: ((e: Event) => void) | null = null;
  onmessage: ((e: MessageEvent) => void) | null = null;
  onclose: ((e: CloseEvent) => void) | null = null;
  /** Whether the page closed it. */
  closed = false;
  /** Whether meshi gives no sign of life on it when the page asks. */
  silent = false;
  readonly sent: (string | Uint8Array)[] = [];
  readonly url: string;

  constructor(url: string) {
    this.url = url;
  }

  send(data: string | Uint8Array): void {
    if (this.closed) throw new Error('something was sent after the end');
    this.sent.push(typeof data === 'string' ? data : data.slice());
    if (data === '{"type":"ping"}' && !this.silent) this.say({ type: 'pong' });
  }

  close(): void {
    this.closed = true;
  }

  /** The messages that the page sent, without what was typed; of one type when one is given. */
  messages(type?: string): Message[] {
    const all = this.sent.filter((s) => typeof s === 'string').map((s) => JSON.parse(s) as Message);
    return type === undefined ? all : all.filter((m) => m.type === type);
  }

  /** What was typed, in all frames together. */
  typed(): string {
    return new TextDecoder().decode(Uint8Array.from(this.sent.flatMap((s) => (typeof s === 'string' ? [] : [...s]))));
  }

  /** The browser got through to meshi. */
  accept(): void {
    this.onopen?.(new Event('open'));
  }

  say(message: Message): void {
    this.onmessage?.(new MessageEvent('message', { data: JSON.stringify(message) }));
  }

  /** What the server shows: a text, or its bytes. */
  show(output: string | Uint8Array): void {
    const bytes = typeof output === 'string' ? new TextEncoder().encode(output) : output;
    // A copy with a buffer of its own, of the window's kind: that is what a browser gives.
    const data = new ArrayBuffer(bytes.length);
    new Uint8Array(data).set(bytes);
    this.onmessage?.({ data } as MessageEvent);
  }

  /** meshi logged in: the shell is there. */
  opened({ minutes = 60, idleSeconds = 900 }: { minutes?: number; idleSeconds?: number } = {}): void {
    this.say({ type: 'opened', id: 'term-example', endsAt: new Date(Date.now() + minutes * 60_000).toISOString(), idleSeconds });
  }

  /** The connection is gone, and nobody says why. */
  cut(): void {
    this.onclose?.(new Event('close') as CloseEvent);
  }
}

/** Gives the page such WebSockets, and returns the list of those that it made. */
export function fakeSockets(): FakeSocket[] {
  const sockets: FakeSocket[] = [];
  vi.stubGlobal(
    'WebSocket',
    class extends FakeSocket {
      constructor(url: string) {
        super(url);
        sockets.push(this);
      }
    },
  );
  return sockets;
}

/** Does something with a socket, and lets the page show what came of it. */
export function says(what: () => void): Promise<void> {
  // eslint-disable-next-line @typescript-eslint/require-await -- act waits for what the page does later only then.
  return act(async () => what());
}
