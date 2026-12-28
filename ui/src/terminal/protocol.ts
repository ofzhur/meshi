// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The messages of a terminal's WebSocket (docs/api.md, "A terminal on a host"):
// text frames are messages, binary frames what is typed and shown.

/** What the page asks for with its first message. */
export interface OpenRequest {
  /** The login that the person saw: user, port and host key; "" while meshi knows no key. */
  login: string;
  /** They compared its host key now. */
  looked: boolean;
  /** The host's name, typed, for a host that a cluster claimed. */
  confirm: string;
  /** The ticket of their second factor. */
  ticket: string;
  /** The page value, on an http address: a browser sends no header of its own with a handshake. */
  page: string;
}

export interface Size {
  cols: number;
  rows: number;
}

export interface Opened {
  type: 'opened';
  /** Its name in the audit log. */
  id: string;
  /** When it ends at the latest, in ms since the epoch, by meshi's clock. */
  endsAt: number;
  /** How long it goes on without a key, in ms. */
  idleMs: number;
}

/** Why a terminal ended, or did not open. */
export interface End {
  /** One of docs/api.md, one of a later meshi, or one of the three below. */
  reason: string;
  /** What stood in the way; "" for most reasons. */
  problem: string;
  /** meshi's sentences for the person; "" for none. */
  message: string;
  /** With the problem factor: code, sign_in, or why there is no second factor. */
  factor: string;
  /** With the problem host-key: the key that the server showed, and the one that meshi knows. */
  hostKey: string;
  knownHostKey: string;
}

/** The connection broke, and meshi said nothing. */
export const CUT = 'cut';
/** There was no connection at all: the browser does not say why. */
export const NO_CONNECTION = 'no-connection';
/** There was none, and meshi does not answer an ordinary request either. */
export const OFFLINE = 'offline';

export interface NotExtended {
  type: 'not-extended';
  factor: string;
  message: string;
}

export type ServerMessage = Opened | { type: 'typed'; bytes: number } | NotExtended | { type: 'ended'; end: End };

/** An end that this page found out itself. */
export function endOf(reason: string, message = ''): End {
  return { reason, problem: '', message, factor: '', hostKey: '', knownHostKey: '' };
}

const text = (v: unknown): string => (typeof v === 'string' ? v : '');
const count = (v: unknown): number => (typeof v === 'number' && Number.isFinite(v) && v > 0 ? v : 0);

/** Reads a message of meshi; null for one that this page does not know: a later meshi may send more. */
export function readMessage(data: string): ServerMessage | null {
  let m: Record<string, unknown>;
  try {
    const parsed: unknown = JSON.parse(data);
    if (typeof parsed !== 'object' || parsed === null) return null;
    m = parsed as Record<string, unknown>;
  } catch {
    return null;
  }
  switch (m.type) {
    case 'opened':
      return { type: 'opened', id: text(m.id), endsAt: Date.parse(text(m.endsAt)), idleMs: count(m.idleSeconds) * 1000 };
    case 'typed':
      return { type: 'typed', bytes: count(m.bytes) };
    case 'not-extended':
      return { type: 'not-extended', factor: text(m.factor), message: text(m.message) };
    case 'ended':
      return {
        type: 'ended',
        end: {
          reason: text(m.reason),
          problem: text(m.problem),
          message: text(m.message),
          factor: text(m.factor),
          hostKey: text(m.hostKey),
          knownHostKey: text(m.knownHostKey),
        },
      };
  }
  return null;
}
