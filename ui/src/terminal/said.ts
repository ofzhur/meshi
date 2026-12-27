// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What the page says of a terminal that ended or did not open, and what a person
// can do about it. meshi's own sentences go first, where it sent some: it knows
// more. So a reason or a problem that this page does not know yet has its words
// too.

import { CUT, NO_CONNECTION, OFFLINE, type End } from './protocol';

/** What a person can do now. */
export type Way =
  /** Opens another one, or asks for what is missing. */
  | 'again'
  | 'set-login'
  | 'inspect'
  /** The host's page has more. */
  | 'host'
  | 'reload'
  /** The documents say what to look at. */
  | 'help';

export interface Said {
  /** The first sentence, in bold. */
  what: string;
  /** What follows it: why, and what helps; "" for nothing. */
  more: string;
  ways: Way[];
}

interface Words {
  /** Where meshi sent no sentence. */
  text: string;
  /** After meshi's sentences, or after text. */
  more?: string;
  /** After both, where a shell had opened. */
  lost?: string;
  ways: Way[];
}

const LOST = 'What ran in the shell ended with it, unless it runs in tmux.';

const REASONS: Record<string, Words> = {
  exited: { text: 'The shell ended.', ways: ['again'] },
  closed: { text: 'You ended the terminal.', ways: ['again'] },
  'server-gone': { text: 'The server does not answer any more.', more: 'It may be restarting, or its network broke.', lost: LOST, ways: ['again'] },
  idle: { text: 'Nobody pressed a key for a while.', more: 'meshi ends a terminal that nobody uses.', lost: LOST, ways: ['again'] },
  'time-limit': { text: 'The time limit is over.', lost: LOST, ways: ['again'] },
  'session-ended': { text: 'Your session ended.', lost: LOST, ways: ['again'] },
  'not-allowed': { text: 'You may not open terminals on this host any more.', ways: ['host'] },
  'turned-off': { text: 'Terminals were turned off.', more: 'Whoever runs meshi turns them on, with terminal.enabled.', ways: ['host'] },
  'host-changed': { text: 'This host changed.', more: 'Look at the host before you open another one.', ways: ['host', 'again'] },
  'not-checked': { text: 'meshi cannot check your session now.', more: 'Try again in a moment.', ways: ['again'] },
  stopping: { text: 'meshi restarts.', ways: ['again'] },
  [CUT]: {
    text: 'The connection to meshi was cut.',
    more: 'The network, a proxy between you and meshi or a computer that slept does that, and none of them says so.',
    lost: `What you typed last may not have arrived. ${LOST}`,
    ways: ['again', 'help'],
  },
  [NO_CONNECTION]: { text: 'No connection.', more: 'A proxy between you and meshi may not pass WebSockets.', ways: ['again', 'help'] },
  [OFFLINE]: { text: 'meshi cannot be reached now.', more: 'Look at the network of this computer, then try again.', ways: ['again'] },
};

const PROBLEMS: Record<string, Words> = {
  operation: { text: 'An operation is under way on this server.', more: 'This page goes on when it is over.', ways: ['host'] },
  'half-written': { text: 'An install did not finish.', ways: ['host'] },
  'no-ipv4': { text: 'The host has no IPv4 address.', ways: ['host'] },
  'no-ssh': { text: 'This server does not accept SSH, so there is no terminal for it.', ways: ['again', 'host'] },
  'no-login': { text: 'meshi has nothing to log in with.', ways: ['set-login', 'host'] },
  'no-host': { text: 'This host is not in meshi any more.', ways: ['again', 'host'] },
  'own-server': { text: 'meshi itself runs on this server.', ways: ['host'] },
  'no-answer': { text: 'The server does not answer.', ways: ['again', 'host'] },
  'no-host-key': { text: 'meshi has not logged in to this server yet.', ways: ['inspect', 'host'] },
  factor: { text: 'meshi needs your second factor again.', ways: ['again'] },
  'login-changed': { text: 'The login of this host is another one than this page showed. Look at it, and compare the host key.', ways: [] },
  'not-looked': { text: "Nobody has confirmed yet that this host key is the server's.", ways: [] },
  confirm: { text: "This host is claimed: what is on it is the cluster's.", ways: [] },
  credentials: { text: 'meshi could not read what it logs in with.', ways: ['again', 'set-login', 'host'] },
  'host-key': { text: 'The server shows another key than the one meshi knows. Do not go on unless you know why.', ways: ['set-login', 'host'] },
  refused: { text: 'The server refused the login.', ways: ['set-login', 'again'] },
  'new-password': { text: 'The server wants a new password, or something else that meshi does not have.', ways: ['again'] },
  'no-terminal': { text: 'The server gives this login no terminal.', ways: ['again'] },
  broken: { text: 'The connection ended before a shell started.', ways: ['again', 'host'] },
  'too-many': { text: 'You have too many terminals open. Close one.', ways: ['again'] },
  message: { text: 'This page and meshi did not understand each other.', more: 'Reload it.', ways: ['reload'] },
};

/** A problem or a reason of a later meshi. */
const UNKNOWN: Words = { text: 'The terminal ended, and meshi did not say why.', ways: ['again', 'host'] };
const NOT_OPENED: Words = { text: 'The terminal did not open, and meshi did not say why.', ways: ['again', 'host'] };

/** The first sentence of a text, and the rest. */
export function firstSentence(text: string): [first: string, rest: string] {
  const m = /^(.*?[.!?])\s+(\S.*)$/s.exec(text);
  return m ? [m[1] ?? '', m[2] ?? ''] : [text, ''];
}

/** What the page says of an end; opened says that there was a shell before it. */
export function said(end: End, opened = false): Said {
  const own = Object.hasOwn(PROBLEMS, end.problem) ? PROBLEMS[end.problem] : undefined;
  const words = own ?? (end.reason === 'not-opened' ? NOT_OPENED : Object.hasOwn(REASONS, end.reason) ? REASONS[end.reason] : undefined) ?? UNKNOWN;
  const [what, rest] = firstSentence(end.message.trim() || words.text);
  const more = [rest, words.more && !rest.includes(words.more) ? words.more : '', opened ? words.lost : ''].filter(Boolean).join(' ');
  return { what, more, ways: end.reason === 'closed' && end.message ? ['reload', 'again'] : words.ways };
}
