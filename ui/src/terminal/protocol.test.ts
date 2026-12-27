// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { readMessage } from './protocol';

describe('a message of meshi', () => {
  it('is read with its times in ms', () => {
    expect(readMessage('{"type":"opened","id":"term-1","endsAt":"2026-12-12T11:00:00Z","idleSeconds":900}')).toEqual({
      type: 'opened',
      id: 'term-1',
      endsAt: Date.UTC(2026, 11, 12, 11),
      idleMs: 900_000,
    });
    expect(readMessage('{"type":"typed","bytes":32768}')).toEqual({ type: 'typed', bytes: 32768 });
  });

  it('says why a terminal ended, with an empty text for what it leaves out', () => {
    expect(readMessage('{"type":"ended","reason":"exited"}')).toEqual({
      type: 'ended',
      end: { reason: 'exited', problem: '', message: '', factor: '', hostKey: '', knownHostKey: '' },
    });
  });

  it.each(['', 'no json', 'null', '[]', '"ended"', '7', '{}', '{"type":"later"}', '{"type":"toString"}'])('that this page does not know is none: %s', (data) => {
    expect(readMessage(data)).toBeNull();
  });

  it('gives no number where there is none', () => {
    expect(readMessage('{"type":"typed","bytes":"9"}')).toEqual({ type: 'typed', bytes: 0 });
    expect(readMessage('{"type":"typed","bytes":-9}')).toEqual({ type: 'typed', bytes: 0 });
    expect(readMessage('{"type":"ended","reason":{"a":1},"message":["x"]}')).toMatchObject({ end: { reason: '', message: '' } });
  });
});
