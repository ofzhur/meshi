// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { endOf } from './protocol';
import { firstSentence, said, type Way } from './said';

/** docs/api.md, "A terminal on a host". */
const REASONS = [
  'exited',
  'closed',
  'server-gone',
  'idle',
  'time-limit',
  'session-ended',
  'not-allowed',
  'turned-off',
  'host-changed',
  'not-checked',
  'stopping',
];
const PROBLEMS = [
  'operation',
  'half-written',
  'no-ipv4',
  'no-ssh',
  'no-login',
  'no-host',
  'own-server',
  'no-answer',
  'no-host-key',
  'factor',
  'login-changed',
  'not-looked',
  'confirm',
  'credentials',
  'host-key',
  'refused',
  'new-password',
  'no-terminal',
  'broken',
  'too-many',
  'message',
];
/** These three the page asks about in its form, which has the button. */
const IN_THE_FORM = ['login-changed', 'not-looked', 'confirm'];

const notOpened = (problem: string, message = '') => ({ ...endOf('not-opened', message), problem });

describe('what the page says of an end', () => {
  it.each([...REASONS, 'cut', 'no-connection', 'offline'])('%s has words and a way out', (reason) => {
    const { what, ways } = said(endOf(reason));
    expect(what).toMatch(/^[A-Zm].*\.$/);
    expect(what).not.toBe(said(endOf('unheard-of')).what);
    expect(ways).not.toEqual([]);
  });

  it.each(PROBLEMS)('not opened with %s has words and a way out', (problem) => {
    const { what, ways } = said(notOpened(problem));
    expect(what).toMatch(/^[A-Zm].*\.$/);
    expect(what).not.toBe(said(notOpened('unheard-of')).what);
    expect(ways.length > 0).toBe(!IN_THE_FORM.includes(problem));
  });

  it("puts meshi's own sentences first, and says nothing twice", () => {
    expect(said(endOf('host-changed', 'An install began on this server, asked for by alice.'))).toEqual({
      what: 'An install began on this server, asked for by alice.',
      more: 'Look at the host before you open another one.',
      ways: ['host', 'again'],
    });
    expect(said(endOf('not-checked', 'meshi cannot check your session now. Try again in a moment.')).more).toBe('Try again in a moment.');
  });

  // These are the sentences of internal/apiserver/terminal_open.go.
  it.each([
    [
      'host-key',
      'The server shows another key than the one meshi knows. If you reinstalled it, set its login and confirm the new key. If not, do not go on.',
      'If you reinstalled it, set its login and confirm the new key. If not, do not go on.',
      'Do not go on unless you know why.',
    ],
    [
      'host-key',
      'What answers is not the rescue system any more that the server waited in. Inspect it, so that meshi looks again.',
      'Inspect it, so that meshi looks again.',
      'Do not go on unless you know why.',
    ],
    [
      'login-changed',
      'The login of this host is another one than the page showed: it is ops, port 2222. Look at its host key.',
      'Look at its host key.',
      'Look at it, and compare the host key.',
    ],
  ])('says what to do once, in the words of meshi where it sent some: %s', (problem, message, more, without) => {
    expect(said(notOpened(problem, message)).more).toBe(more);
    expect(said(notOpened(problem)).more).toBe(without);
  });

  it.each(['server-gone', 'idle', 'time-limit', 'session-ended', 'cut'])('says that the shell is gone only where there was one: %s', (reason) => {
    expect(said(endOf(reason), true).more).toMatch(/What ran in the shell ended with it, unless it runs in tmux\.$/);
    const { what, more } = said(endOf(reason));
    expect(`${what} ${more}`).not.toMatch(/shell|typed/);
  });

  it('says of a connection that was cut that the last keys may be lost', () => {
    expect(said(endOf('cut'), true).more).toContain('What you typed last may not have arrived.');
  });

  it.each([
    ['a reason', endOf('moved', 'The server moved to another ISP. Open it there.'), 'The server moved to another ISP.', 'Open it there.'],
    ['a problem', notOpened('too-late', 'It is too late today.'), 'It is too late today.', ''],
    ['a problem of a known reason', { ...endOf('not-allowed', 'meshi itself runs here.'), problem: 'something' }, 'meshi itself runs here.', ''],
    ['a reason without a sentence', endOf('moved'), 'The terminal ended, and meshi did not say why.', ''],
    ['a problem without a sentence', notOpened('too-late'), 'The terminal did not open, and meshi did not say why.', ''],
    ['the name of something in every object', endOf('constructor'), 'The terminal ended, and meshi did not say why.', ''],
    ['no reason', endOf(''), 'The terminal ended, and meshi did not say why.', ''],
  ])('has words for %s of a later meshi', (_, end, what, more) => {
    const s = said(end);
    expect(s).toMatchObject({ what, more });
    expect(s.ways).toContain<Way>('host');
  });

  it('says that the machine of meshi is why, when it was allowed before', () => {
    const s = said({ ...endOf('not-allowed', 'meshi itself runs on this server. There is no terminal for it.'), problem: 'own-server' });
    expect(s.what).toBe('meshi itself runs on this server.');
    expect(s.ways).toEqual(['host']);
  });

  it('offers a reload where this page and meshi did not understand each other', () => {
    expect(said(endOf('closed', 'This page sent something that meshi does not know.')).ways).toEqual(['reload', 'again']);
    expect(said(endOf('closed')).ways).toEqual(['again']);
  });

  it('takes a sentence apart at its first end, not in an address', () => {
    expect(firstSentence('The server at 192.0.2.7 does not answer. Look at it.')).toEqual(['The server at 192.0.2.7 does not answer.', 'Look at it.']);
    expect(firstSentence('no end')).toEqual(['no end', '']);
  });
});
