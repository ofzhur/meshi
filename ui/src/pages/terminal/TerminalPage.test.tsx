// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The page of a terminal, with the library itself and a WebSocket that the test
// answers: what it asks for, what it says, and what it sends.

import { act, screen, waitFor, within } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { http, HttpResponse, type HttpHandler } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { HostDetail, Operation } from '../../api/types';
import { Factors } from '../../auth/factor';
import { hold } from '../../test/fixtures';
import { createMockState, type MockState } from '../../test/mockApi';
import { apiError, newTicket, TOTP_CODE } from '../../test/mockAuth';
import { fakeSockets, KEY_A, KEY_B, says, sshOf, type FakeSocket } from '../../test/mockTerminal';
import { renderApp } from '../../test/render';
import { READ_MS } from './requests';

const HOST = 'robot-main-2345678';
const PAGE = `/hosts/default/${HOST}/terminal`;

/** The channel of the tabs of one address: every tab hears the others, not itself. */
class Channel {
  static tabs: Channel[] = [];
  onmessage: ((e: MessageEvent) => void) | null = null;
  readonly name: string;
  constructor(name: string) {
    this.name = name;
    Channel.tabs.push(this);
  }
  postMessage(data: unknown) {
    for (const c of [...Channel.tabs]) if (c !== this && c.name === this.name) c.onmessage?.({ data } as MessageEvent);
  }
  close() {
    Channel.tabs = Channel.tabs.filter((c) => c !== this);
  }
}

let sockets: FakeSocket[];
beforeEach(() => {
  Channel.tabs = [];
  sockets = fakeSockets();
  vi.stubGlobal('BroadcastChannel', Channel);
});
afterEach(() => {
  vi.unstubAllGlobals();
});

interface Setting {
  change?: Partial<HostDetail>;
  ssh?: Parameters<typeof sshOf>[0];
  /** Another tab has a ticket of this person. */
  ticket?: boolean;
  as?: string;
  overrides?: HttpHandler[];
  prepare?: (state: MockState) => void;
  /** The session does not end for want of a key while the test turns the clock. */
  sessionLasts?: boolean;
  /** What the button Terminal left: by default it was pressed for this host just now. */
  mark?: { host: string; at: number } | null;
}

const hostOf = (state: MockState) => state.hosts.find((h) => h.name === HOST)!;

/** Opens the page for alice, whose app gives TOTP_CODE. */
function openPage({ change = {}, ssh = {}, ticket = false, as = 'alice', overrides = [], prepare, sessionLasts = false, mark }: Setting = {}) {
  const state = createMockState();
  state.terminal = true;
  state.auth.asksAgain = true;
  Object.assign(hostOf(state), { ssh: sshOf(ssh), ...change });
  prepare?.(state);
  if (mark !== null) localStorage.setItem('meshi.terminal', JSON.stringify(mark ?? { host: `default/${HOST}`, at: Date.now() }));
  const other = new Factors();
  other.open();
  other.setUser(as);
  const app = renderApp({ path: PAGE, signedInAs: as, state, overrides });
  if (sessionLasts) state.auth.cookie!.info.idleExpiresAt = new Date(Date.now() + 10 * 3600_000).toISOString();
  /** The ticket of the other tab, which this one hears of. */
  const give = () => {
    const t = newTicket(state.auth, state.auth.cookie!);
    other.keep(t);
    return t.ticket;
  };
  if (ticket) give();
  return { ...app, state, give, change: (c: Partial<HostDetail>) => Object.assign(hostOf(state), c) };
}

/** The page's WebSocket after n others, once it has one. */
const socket = (n = 0) => waitFor(() => sockets[n] ?? Promise.reject(new Error(`no WebSocket ${n}`)));

/** Opens the page and its shell without a question. */
async function openShell(setting: Setting = {}, how?: Parameters<FakeSocket['opened']>[0]) {
  const page = openPage({ ticket: true, ...setting });
  const s = await socket();
  await says(() => s.accept());
  await says(() => s.opened(how));
  await screen.findByRole('button', { name: 'End' });
  return { ...page, s };
}

const form = () => screen.findByTestId('terminal-ask');
const codeField = () => screen.findByLabelText('Code from your authenticator app');
const openButton = () => screen.getByRole('button', { name: 'Open' });
const tick = () => screen.getByLabelText("This is the server's key");
const typeCode = async (user: UserEvent, code = TOTP_CODE) => user.type(await codeField(), code);

describe('one click', () => {
  it('opens the shell for somebody with a ticket, on a host with a confirmed login', async () => {
    const { state } = openPage({ ticket: true });
    const s = await socket();
    expect(s.url).toBe(`ws://localhost:3000/api/v1/hosts/default/${HOST}/terminal`);
    expect(s.sent).toEqual([]);
    await says(() => s.accept());
    const ticket = [...state.auth.tickets.keys()].at(-1);
    expect(s.messages()).toEqual([
      { type: 'open', login: `root 22 ${KEY_A}`, looked: false, confirm: '', ticket, page: '', cols: 80, rows: 24 },
    ]);
    expect(screen.getByTestId('terminal-target')).toHaveTextContent('root@192.0.2.78, port 22');
    expect(screen.queryByTestId('terminal-ask')).not.toBeInTheDocument();
    await says(() => s.opened());
    expect(screen.getByTestId('terminal-ends')).toHaveTextContent(/^ends at \d/);
    expect(screen.getByTestId('terminal-said')).toHaveTextContent('The terminal on worker-07 is open. Your keys go to the server.');
    expect(document.title).toBe('worker-07 – terminal');
    // Nobody was asked for a code, and the ticket is nowhere but in the message.
    expect(state.auth.proofs).toEqual([]);
    expect(document.body.innerHTML).not.toContain(ticket);
    expect(JSON.stringify([{ ...localStorage }, { ...sessionStorage }, window.location.href])).not.toContain(ticket);
    // The mark of the button is good for one page.
    expect(localStorage.getItem('meshi.terminal')).toBeNull();
  });

  // Any site can lead a browser to this address, while somebody types there.
  it.each<[string, Setting['mark']]>([
    ['nobody pressed the button', null],
    ['it was pressed for another host', { host: 'default/cloud-main-1', at: Date.now() }],
    ['it was pressed long ago', { host: `default/${HOST}`, at: Date.now() - 60_000 }],
  ])('is wanted on this page where %s', async (_, mark) => {
    const { user } = openPage({ ticket: true, mark });
    await form();
    expect(openButton()).not.toHaveFocus();
    await user.keyboard('rm -rf /{Enter} {Enter}');
    expect(sockets).toEqual([]);
    expect(screen.getByTestId('terminal-login')).toHaveTextContent('Logs in as root on 192.0.2.78');
    await user.click(openButton());
    const s = await socket();
    await says(() => s.accept());
    expect(s.messages()[0]).toMatchObject({ login: `root 22 ${KEY_A}`, looked: false });
    expect(s.typed()).toBe('');
  });

  it.each<[string, Setting]>([
    ['nobody confirmed the login', { ssh: { lookedAt: false } }],
    ['it is a cluster’s', { change: { consumer: { namespace: 'default', name: 'worker-3', kind: 'Machine' } as HostDetail['consumer'] } }],
    ['there is no ticket', { ticket: false }],
  ])('does not where %s', async (_, setting) => {
    openPage({ ticket: true, ...setting });
    await form();
    expect(sockets).toEqual([]);
  });

  it('says on the shell’s page what the form would have said', async () => {
    const complained = vi.spyOn(console, 'error');
    const { user } = await openShell({
      change: { hold: hold(), power: 'off' },
      ssh: { whose: 'host', user: 'admin' },
    });
    const notes = screen.getByTestId('terminal-notes');
    expect(within(notes).getByTestId('line-own-login')).toHaveTextContent('This host has a login of its own');
    expect(within(notes).getByTestId('line-held')).toHaveTextContent('left worker-07 alone');
    expect(within(notes).getByTestId('line-off')).toHaveTextContent(/^meshi last saw this server off at \d/);
    await user.click(within(notes).getByRole('button', { name: 'Hide' }));
    expect(screen.queryByTestId('terminal-notes')).not.toBeInTheDocument();
    expect(complained).not.toHaveBeenCalled();
  });
});

describe('the form', () => {
  it('asks for a login that nobody confirmed: the key and the code, and sends both', async () => {
    const { user, state } = openPage({ ssh: { lookedAt: false, user: 'admin', port: 2222 } });
    await form();
    expect(screen.getByTestId('terminal-login')).toHaveTextContent("Logs in as admin on 192.0.2.78, port 2222, with the account's key.");
    const key = screen.getByTestId('terminal-key');
    expect(key).toHaveTextContent(KEY_A);
    expect(key).toHaveTextContent('Nobody has opened a terminal with this key yet.');
    expect(key).toHaveTextContent('for k in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf "$k"; done');
    await typeCode(user);
    await user.click(openButton());
    expect(screen.getByRole('alert')).toHaveTextContent('Compare the key');
    expect(tick()).toHaveFocus();
    // The code was not used up for that.
    expect(state.auth.proofs.filter((p) => p.code !== undefined)).toEqual([]);
    await user.click(tick());
    await user.click(openButton());
    const s = await socket();
    await says(() => s.accept());
    expect(s.messages()[0]).toMatchObject({ login: `admin 2222 ${KEY_A}`, looked: true, confirm: '' });
    expect(state.auth.proofs.at(-1)).toEqual({ code: TOTP_CODE, for: 'terminal', host: `default/${HOST}` });
    await says(() => s.opened());
    // They have read the form: the bar says the rest.
    expect(screen.queryByTestId('terminal-notes')).not.toBeInTheDocument();
    // The code and the ticket stay in this page's memory.
    const ticket = [...state.auth.tickets.keys()].at(-1)!;
    expect(s.messages()[0]).toMatchObject({ ticket });
    const kept = JSON.stringify([{ ...localStorage }, { ...sessionStorage }, window.location.href, document.cookie, document.body.innerHTML]);
    expect(kept).not.toContain(ticket);
    expect(kept).not.toContain(TOTP_CODE);
  });

  it('asks only for the code on a host with a confirmed login, with the field ready', async () => {
    const { user } = openPage();
    const field = await codeField();
    expect(field).toHaveFocus();
    expect(screen.queryByTestId('terminal-key')).not.toBeInTheDocument();
    expect(await form()).toHaveTextContent(`Host key ${KEY_A}, confirmed at an earlier terminal.`);
    await user.keyboard(`${TOTP_CODE}{Enter}`);
    const s = await socket();
    await says(() => s.accept());
    expect(s.messages()[0]).toMatchObject({ looked: false });
  });

  it('says a code that was not taken, and takes another one', async () => {
    const { user } = openPage();
    await typeCode(user, '000000');
    await user.click(openButton());
    expect(await screen.findByText(/The code was not accepted/)).toBeInTheDocument();
    expect(await codeField()).toHaveValue('');
    expect(await codeField()).toHaveFocus();
    expect(sockets).toEqual([]);
    await typeCode(user, 'rc-alice-1');
    await user.click(openButton());
    expect(await screen.findByText(/A recovery code does not count here/)).toBeInTheDocument();
    await user.clear(await codeField());
    await typeCode(user);
    await user.click(openButton());
    await socket();
  });

  it('wants the name of a server that a cluster claimed, each time', async () => {
    const consumer = { namespace: 'default', name: 'worker-3', kind: 'Machine' } as HostDetail['consumer'];
    const { user } = openPage({ ticket: true, change: { consumer } });
    await form();
    expect(screen.getByTestId('line-claimed')).toHaveTextContent("worker-3: what is on it is the cluster's.");
    const name = screen.getByLabelText(/Type the host's object name/);
    await user.type(name, 'worker-07');
    await user.click(await screen.findByRole('button', { name: 'Open' }));
    expect(name).toHaveFocus();
    expect(name).toBeInvalid();
    expect(sockets).toEqual([]);
    await user.clear(name);
    await user.type(name, HOST);
    await user.click(openButton());
    const s = await socket();
    await says(() => s.accept());
    expect(s.messages()[0]).toMatchObject({ confirm: HOST, looked: false });
    await says(() => s.opened());
    await user.click(screen.getByRole('button', { name: 'End' }));
    await user.click(await screen.findByRole('button', { name: 'Open again' }));
    await form();
    expect(screen.getByLabelText(/Type the host's object name/)).toHaveValue('');
    expect(sockets).toHaveLength(1);
  });

  it.each<[string, Setting, string]>([
    ['changed', { ssh: { user: 'ops', port: 2222, lookedAt: false, confirmedLogin: `root 22 ${KEY_A}` } }, 'it was root, port 22.'],
    ['changed', { ssh: { hostKey: KEY_B, lookedAt: false, confirmedLogin: `root 22 ${KEY_A}` } }, 'somebody may be in between'],
    ['own-login', { ssh: { whose: 'host' } }, 'This host has a login of its own, set by whoever may change hosts.'],
    ['installed', { ssh: { whose: 'installed', user: 'ops' } }, 'meshi logs in as ops, the administrator of this install.'],
    ['rescue', { ssh: { whose: 'rescue' } }, 'This is the rescue system. It is gone at the next restart'],
    ['off', { change: { power: 'off' } }, 'meshi last saw this server off'],
    ['held', { change: { hold: hold({ note: 'bob needs it' }) } }, '“bob needs it”'],
  ])('says what one has to know of the server: %s', async (line, setting, text) => {
    openPage(setting);
    await form();
    expect(screen.getByTestId(`line-${line}`)).toHaveTextContent(text);
  });

  it('says when meshi last saw the server off, by the sync that saw it', async () => {
    openPage({ change: { power: 'off', lastSeen: '2026-12-10T09:30:00Z', detailsUpdated: '2026-11-01T00:00:00Z' } });
    await form();
    const day = new Date('2026-12-10T09:30:00Z').toLocaleDateString(undefined, { day: 'numeric', month: 'short' });
    const line = screen.getByTestId('line-off').textContent;
    expect(line).toMatch(/^meshi last saw this server off at \d/);
    // One full stop, also where the day itself ends in one: 10. Dez.
    expect(line.endsWith(day.endsWith('.') ? ` on ${day}` : ` on ${day}.`)).toBe(true);
  });

  it('says of a key that the last terminal had too that only the rest is new', async () => {
    openPage({ ssh: { user: 'ops', lookedAt: false, confirmedLogin: `root 22 ${KEY_A}` } });
    await form();
    expect(screen.getByTestId('terminal-key')).toHaveTextContent('The last terminal had this key too, with another user or port.');
    expect(screen.getByTestId('terminal-key')).not.toHaveTextContent('Nobody has opened a terminal with this key yet.');
    expect(tick()).not.toBeChecked();
  });

  it('takes nothing of what a server or a user is called as anything but text', async () => {
    openPage({ change: { serverName: '<b>x</b>', hold: hold({ note: '<img src=x>' }) }, ssh: { user: '<i>root</i>' } });
    await form();
    expect(screen.getByTestId('terminal-login')).toHaveTextContent('<i>root</i>');
    expect(document.body.querySelector('b, i, img[src=x]')).toBeNull();
    expect(document.title).toBe('<b>x</b> – terminal');
  });
});

describe('a cluster that claims the server while the page is open', () => {
  it('is never passed by: the form names the new one, and what was typed for another is gone', async () => {
    const claim = (name: string) => ({ consumer: { namespace: 'default', name, kind: 'Machine' } as HostDetail['consumer'] });
    const { user, change, queryClient } = openPage({ ticket: true, ssh: { lookedAt: false } });
    const name = () => screen.getByLabelText(/Type the host's object name/);
    await form();
    await user.click(tick());
    // Nothing told the page yet.
    change(claim('worker-3'));
    await user.click(await screen.findByRole('button', { name: 'Open' }));
    expect(await screen.findByTestId('terminal-note')).toHaveTextContent("This host is claimed: what is on it is the cluster's.");
    expect(screen.getByTestId('line-claimed')).toHaveTextContent('worker-3');
    expect(tick()).not.toBeChecked();
    await user.click(tick());
    await user.type(name(), HOST);
    change(claim('worker-4'));
    await user.click(openButton());
    await waitFor(() => expect(screen.getByTestId('line-claimed')).toHaveTextContent('worker-4'));
    expect(name()).toHaveValue('');
    // The page hears of it by itself.
    await user.type(name(), HOST);
    change(claim('worker-5'));
    await act(() => queryClient.invalidateQueries());
    await waitFor(() => expect(screen.getByTestId('line-claimed')).toHaveTextContent('worker-5'));
    expect(name()).toHaveValue('');
    expect(sockets).toEqual([]);
  });
});

describe('a login that changes while the page is open', () => {
  it('is never opened unseen: the form shows the new one, and the tick is gone', async () => {
    const { user, change, queryClient } = openPage({ ssh: { lookedAt: false }, ticket: true });
    await form();
    await user.click(tick());
    // Nothing told the page yet.
    change({ ssh: sshOf({ lookedAt: false, user: 'mallory' }) });
    await user.click(await screen.findByRole('button', { name: 'Open' }));
    expect(await screen.findByTestId('terminal-note')).toHaveTextContent('The login of this host is another one than this page showed.');
    expect(screen.getByTestId('terminal-login')).toHaveTextContent('Logs in as mallory');
    expect(tick()).not.toBeChecked();
    expect(sockets).toEqual([]);
    // The page hears of it by itself.
    await user.click(tick());
    change({ ssh: sshOf({ lookedAt: false, hostKey: KEY_B }) });
    await act(() => queryClient.invalidateQueries());
    await waitFor(() => expect(screen.getByTestId('terminal-key')).toHaveTextContent(KEY_B));
    expect(tick()).not.toBeChecked();
    expect(sockets).toEqual([]);
  });

  it('asks for the key again, also where somebody confirmed it meanwhile', async () => {
    const { user, change, s } = await openShell();
    change({ ssh: sshOf({ hostKey: KEY_B, lookedAt: true }) });
    await says(() => s.say({ type: 'ended', reason: 'host-changed', message: 'The login of this host changed.' }));
    await user.click(await screen.findByRole('button', { name: 'Open again' }));
    expect(await screen.findByTestId('terminal-key')).toHaveTextContent(KEY_B);
    expect(screen.getByTestId('terminal-key')).toHaveTextContent('This page showed another login before.');
    expect(sockets).toHaveLength(1);
    await user.click(openButton());
    expect(sockets).toHaveLength(1);
    await user.click(tick());
    await user.click(openButton());
    const second = await socket(1);
    await says(() => second.accept());
    expect(second.messages()[0]).toMatchObject({ login: `root 22 ${KEY_B}`, looked: true });
  });

  it('changes nothing of what stands above a terminal that is open', async () => {
    const { change, queryClient, s } = await openShell();
    change({ serverName: 'another-name', ssh: sshOf({ user: 'mallory', address: '192.0.2.99', port: 2222, lookedAt: false }) });
    await act(() => queryClient.invalidateQueries());
    expect(screen.getByTestId('terminal-target')).toHaveTextContent('root@192.0.2.78, port 22');
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('worker-07');
    expect(document.title).toBe('worker-07 – terminal');
    // The text of the old one stays below its own name, too.
    await says(() => s.say({ type: 'ended', reason: 'host-changed', message: 'The login of this host changed.' }));
    expect(screen.getByTestId('terminal-target')).toHaveTextContent('root@192.0.2.78, port 22');
    expect(sockets).toHaveLength(1);
  });

  it('is asked about once meshi says it', async () => {
    const { change } = openPage({ ticket: true });
    const s = await socket();
    await says(() => s.accept());
    change({ ssh: sshOf({ user: 'ops', lookedAt: false }) });
    const message = 'The login of this host is another one than the page showed: it is ops, port 22. Look at its host key.';
    await says(() => s.say({ type: 'ended', reason: 'not-opened', problem: 'login-changed', message }));
    expect((await screen.findByTestId('terminal-note')).textContent).toBe(message);
    expect(screen.getByTestId('terminal-login')).toHaveTextContent('Logs in as ops');
    expect(tick()).not.toBeChecked();
  });
});

describe('an open shell', () => {
  it('gets what is typed, shows what comes back, and says that it was drawn', async () => {
    const { user, s } = await openShell();
    const field = screen.getByLabelText('Terminal on worker-07');
    expect(field).toHaveFocus();
    await user.keyboard('uptime{Enter}');
    expect(s.typed()).toBe('uptime\r');
    await says(() => s.show('up 7 days\r\n'));
    await waitFor(() => expect(s.messages('shown')).toEqual([{ type: 'shown', bytes: 11 }]));
  });

  it('ends with its button; the text stays, and nothing is sent after that', async () => {
    const { user, s } = await openShell();
    await says(() => s.show('the last words\r\n'));
    await user.click(screen.getByRole('button', { name: 'End' }));
    const end = await screen.findByTestId('terminal-end');
    expect(end).toHaveTextContent('You ended the terminal.');
    expect(end).toHaveFocus();
    expect(s.closed).toBe(true);
    expect(screen.getByTestId('terminal')).toBeInTheDocument();
    expect(document.title).toBe('worker-07 – terminal ended');
    const sent = s.sent.length;
    await user.click(screen.getByTestId('terminal'));
    await user.keyboard('rm -rf /{Enter}');
    expect(s.sent).toHaveLength(sent);
    await user.click(screen.getByRole('button', { name: 'Open again' }));
    const second = await socket(1);
    await says(() => second.accept());
    await says(() => second.opened());
    await user.keyboard('ls{Enter}');
    expect(second.typed()).toBe('ls\r');
    expect(s.sent).toHaveLength(sent);
  });

  it.each([
    ['exited', '', 'The shell ended.'],
    ['host-changed', 'An install began on this server, asked for by alice.', 'An install began on this server, asked for by alice. Look at the host'],
    ['server-gone', '', 'The server does not answer any more.'],
    // The person closed nothing: meshi heard nothing of this page.
    ['closed', '', 'The connection to meshi was cut.'],
    ['a-later-one', 'The moon is full. Wait for the sun.', 'The moon is full. Wait for the sun.'],
    ['a-later-one', '', 'The terminal ended, and meshi did not say why.'],
  ])('says why it ended, on the page and to a screen reader: %s', async (reason, message, text) => {
    const { s } = await openShell();
    await says(() => s.say({ type: 'ended', reason, message }));
    expect(await screen.findByTestId('terminal-end')).toHaveTextContent(text);
    expect(screen.getByTestId('terminal-said')).toHaveTextContent(`The terminal ended. ${text}`);
    expect(screen.getByRole('button', { name: 'Open again' })).toBeEnabled();
  });

  it('says that the connection was cut where nobody said it', async () => {
    const { s } = await openShell();
    await says(() => s.cut());
    const end = await screen.findByTestId('terminal-end');
    expect(end).toHaveTextContent('The connection to meshi was cut.');
    expect(within(end).getByRole('link', { name: 'What to look at' })).toHaveAttribute('href', expect.stringContaining('troubleshooting.md#no-terminal-opens'));
  });

  it('asks before a paste of several lines, and shows what it would send', async () => {
    const { user, s } = await openShell();
    const paste = async (text: string) => {
      const e = Object.assign(new Event('paste', { bubbles: true, cancelable: true }), { clipboardData: { getData: () => text } });
      await says(() => void screen.getByLabelText('Terminal on worker-07').dispatchEvent(e));
    };
    await paste('echo one\x1b[201~\u200b\nreboot\n');
    const dialog = await screen.findByRole('dialog', { name: 'Paste 2 lines?' });
    expect(within(dialog).getByTestId('paste-text')).toHaveTextContent('echo one⟨U+200B⟩ reboot');
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toBeInTheDocument();
    expect(s.typed()).toBe('');
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(s.typed()).toBe('');
    await paste('ls\nuptime\n');
    await user.click(await screen.findByRole('button', { name: 'Paste' }));
    expect(s.typed()).toBe('ls\ruptime\r');
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    // The keys go to the server again.
    await user.keyboard('x');
    expect(s.typed()).toBe('ls\ruptime\rx');
  });

  it('asks before one leaves the page with the shell open, and ends it then', async () => {
    const { user, router, s } = await openShell();
    act(() => void router.navigate('/'));
    const dialog = await screen.findByRole('dialog', { name: 'End the terminal and leave?' });
    await user.click(within(dialog).getByRole('button', { name: 'Stay' }));
    expect(s.closed).toBe(false);
    act(() => void router.navigate('/'));
    await user.click(await screen.findByRole('button', { name: 'End and leave' }));
    await screen.findByRole('heading', { name: 'Hosts', level: 1 });
    expect(s.closed).toBe(true);
    expect(document.title).not.toContain('terminal');
  });

  it('has the keys of a touch screen, whose Ctrl is for the next key', async () => {
    const { user, s } = await openShell();
    const keys = screen.getByRole('group', { name: 'Keys' });
    await user.click(within(keys).getByRole('button', { name: 'Escape' }));
    await user.click(within(keys).getByRole('button', { name: 'Arrow up' }));
    const ctrl = within(keys).getByRole('button', { name: 'Ctrl' });
    expect(ctrl).toHaveClass('bg-surface');
    await user.click(ctrl);
    expect(ctrl).toHaveAttribute('aria-pressed', 'true');
    // One background, not two of which the later one in the style sheet counts.
    expect(ctrl).toHaveClass('bg-accent-soft');
    expect(ctrl).not.toHaveClass('bg-surface');
    screen.getByLabelText('Terminal on worker-07').focus();
    await user.keyboard('cc');
    expect(s.typed()).toBe('\x1b\x1b[A\x03c');
    expect(ctrl).toHaveAttribute('aria-pressed', 'false');
  });

  it('keeps the page’s name for the server whatever the server sends', async () => {
    const { s } = await openShell();
    await says(() => s.show('\x1b]0;evil\x07\x1b]2;evil\x07\x1b]52;c;ZXZpbA==\x07\x1b]8;;https://evil.example.com\x07x\x1b]8;;\x07'));
    await waitFor(() => expect(s.messages('shown')).not.toEqual([]));
    expect(document.title).toBe('worker-07 – terminal');
    expect(screen.getByTestId('terminal-target')).toHaveTextContent('root@192.0.2.78, port 22');
    expect(document.querySelector('a[href*="evil"]')).toBeNull();
  });

  it('is gone with the page', async () => {
    const { unmount, s } = await openShell();
    unmount();
    expect(s.closed).toBe(true);
    expect(sockets).toHaveLength(1);
  });
});

describe('the warnings and more time', () => {
  /** An open shell whose session lasts, and this computer's clock for the test. */
  async function openForLong(how: Parameters<FakeSocket['opened']>[0]) {
    vi.useFakeTimers({ toFake: ['Date'] });
    const page = await openShell({ sessionLasts: true }, how);
    return { ...page, later: (minutes: number) => vi.setSystemTime(Date.now() + minutes * 60_000) };
  }
  afterEach(() => vi.useRealTimers());

  it('come before the end, with (!) in the tab’s title and for a screen reader, and a key does not take them away', async () => {
    const { user, later } = await openForLong({ minutes: 60, idleSeconds: 7200 });
    expect(document.title).toBe('worker-07 – terminal');
    later(56);
    expect(await screen.findByTestId('terminal-end-warning')).toHaveTextContent(/^This terminal ends in [34]:\d\d\. *Extend to 1 hour$/);
    expect(document.title).toBe('(!) worker-07 – terminal');
    expect(screen.getByTestId('terminal-said')).toHaveTextContent('This terminal ends in a few minutes.');
    await user.keyboard('x');
    expect(screen.getByTestId('terminal-end-warning')).toBeInTheDocument();
  });

  it('come before the idle limit, and a key takes them away', async () => {
    const { user, later, s } = await openForLong({ minutes: 60, idleSeconds: 900 });
    later(14);
    expect(await screen.findByTestId('terminal-warning')).toHaveTextContent('Nobody has pressed a key for a while: this terminal ends in');
    expect(document.title).toBe('(!) worker-07 – terminal');
    await user.keyboard('x');
    expect(screen.queryByTestId('terminal-warning')).not.toBeInTheDocument();
    expect(document.title).toBe('worker-07 – terminal');
    expect(s.messages('active')).toHaveLength(1);
  });

  it.each([
    ['the terminal ends then too', 900],
    ['the terminal would go on', 7200],
  ])('are one with that of the session, which takes no key from the shell: %s', async (_, idleSeconds) => {
    vi.useFakeTimers({ toFake: ['Date'] });
    const { user, s, state } = await openShell({}, { minutes: 60, idleSeconds });
    vi.setSystemTime(Date.now() + 13.5 * 60_000);
    document.dispatchEvent(new Event('visibilitychange'));
    await waitFor(() =>
      expect(screen.getByTestId('terminal-warning')).toHaveTextContent(
        /^Nobody has pressed a key for a while: this terminal ends in 1:\d\d, and you are signed out\. Any key keeps both\.$/,
      ),
    );
    expect(document.title).toBe('(!) worker-07 – terminal');
    expect(screen.getByTestId('terminal-said')).toHaveTextContent('any key keeps both');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    const before = state.auth.activity;
    await user.keyboard('ls{Enter}');
    expect(s.typed()).toBe('ls\r');
    await waitFor(() => expect(screen.queryByTestId('terminal-warning')).not.toBeInTheDocument());
    // Once, not for each key.
    expect(state.auth.activity).toBe(before + 1);
    expect(s.messages('active')).toHaveLength(1);
    expect(document.title).toBe('worker-07 – terminal');
    expect(s.closed).toBe(false);
  });

  it('are the dialog of the session again once the shell is gone', async () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    const { user, s } = await openShell({}, { minutes: 60, idleSeconds: 900 });
    vi.setSystemTime(Date.now() + 13.5 * 60_000);
    document.dispatchEvent(new Event('visibilitychange'));
    await screen.findByTestId('terminal-warning');
    await says(() => s.say({ type: 'ended', reason: 'exited' }));
    await user.click(await screen.findByRole('button', { name: 'Stay signed in' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });

  it('move the end with the ticket that is there', async () => {
    const { user, s, state } = await openShell({}, { minutes: 60 });
    await user.click(screen.getByRole('button', { name: 'Extend to 1 hour' }));
    expect(s.messages('extend')).toEqual([{ type: 'extend', ticket: [...state.auth.tickets.keys()].at(-1) }]);
    expect(screen.queryByTestId('terminal-more')).not.toBeInTheDocument();
  });

  it('ask for a code when the last one is too old, outside the terminal, and give the keys back', async () => {
    const { user, s, state } = await openShell({}, { minutes: 60 });
    await user.click(screen.getByRole('button', { name: 'Extend to 1 hour' }));
    await says(() => s.say({ type: 'not-extended', factor: 'code', message: 'The code is too old.' }));
    const strip = await screen.findByTestId('terminal-more');
    const field = within(strip).getByLabelText('Code from your authenticator app');
    expect(field).toHaveFocus();
    expect(screen.getByTestId('terminal')).not.toContainElement(field);
    await user.keyboard(`${TOTP_CODE}{Enter}`);
    await waitFor(() => expect(s.messages('extend')).toHaveLength(2));
    expect(s.messages('extend')[1]).toEqual({ type: 'extend', ticket: [...state.auth.tickets.keys()].at(-1) });
    expect(s.typed()).toBe('');
    await waitFor(() => expect(screen.queryByTestId('terminal-more')).not.toBeInTheDocument());
    expect(screen.getByLabelText('Terminal on worker-07')).toHaveFocus();
  });

  it('say why somebody gets no more time, and offer it no more', async () => {
    const { user, s } = await openShell({}, { minutes: 60 });
    await user.click(screen.getByRole('button', { name: 'Extend to 1 hour' }));
    // The sentence of internal/auth/httpauth/person.go: it says nothing of what a sign-in ends.
    await says(() => s.say({ type: 'not-extended', factor: 'sign_in', message: 'A terminal needs a sign-in with Google from the last 15 minutes.' }));
    const strip = await screen.findByTestId('terminal-not-extended');
    expect(strip).toHaveTextContent('A terminal needs a sign-in with Google from the last 15 minutes. More time takes another sign-in, and that ends this terminal.');
    expect(screen.queryByRole('button', { name: 'Extend to 1 hour' })).not.toBeInTheDocument();
    // That was about this terminal: the next one has the button, and no such line.
    await says(() => s.say({ type: 'ended', reason: 'exited' }));
    await user.click(await screen.findByRole('button', { name: 'Open again' }));
    await typeCode(user);
    await user.click(openButton());
    const second = await socket(1);
    await says(() => second.accept());
    await says(() => second.opened({ minutes: 60 }));
    expect(screen.queryByTestId('terminal-not-extended')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Extend to 1 hour' })).toBeEnabled();
  });

  it('keep the button and the ticket where meshi could not look just now', async () => {
    const { user, s, state } = await openShell({}, { minutes: 60 });
    const more = () => screen.getByRole('button', { name: 'Extend to 1 hour' });
    await user.click(more());
    await says(() => s.say({ type: 'not-extended', message: 'meshi cannot check your session now.' }));
    expect(await screen.findByTestId('terminal-not-extended')).toHaveTextContent('meshi cannot check your session now. Try again in a moment.');
    await user.click(more());
    await waitFor(() => expect(s.messages('extend')).toHaveLength(2));
    expect(s.messages('extend')[1]?.ticket).toBe([...state.auth.tickets.keys()].at(-1));
    expect(screen.queryByTestId('terminal-not-extended')).not.toBeInTheDocument();
    expect(state.auth.proofs).toEqual([]);
  });

  it('ask for no code in the next terminal that the one before was asked for', async () => {
    const { user, s, give } = await openShell({}, { minutes: 60 });
    await user.click(screen.getByRole('button', { name: 'Extend to 1 hour' }));
    await says(() => s.say({ type: 'not-extended', factor: 'code', message: 'A terminal needs a code from the last 15 minutes.' }));
    await screen.findByTestId('terminal-more');
    await says(() => s.say({ type: 'ended', reason: 'exited' }));
    give();
    await user.click(await screen.findByRole('button', { name: 'Open again' }));
    const second = await socket(1);
    await says(() => second.accept());
    await says(() => second.opened({ minutes: 60 }));
    expect(screen.queryByTestId('terminal-more')).not.toBeInTheDocument();
  });

  it('say that the end is the session’s, which nothing moves', async () => {
    const { s, state } = await openShell({}, { minutes: 480 });
    const { expiresAt } = state.auth.cookie!.info;
    await says(() => s.say({ type: 'opened', id: 'term-1', endsAt: expiresAt, idleSeconds: 900 }));
    expect(screen.getByTestId('terminal-ends')).toHaveTextContent(/^ends with your session at/);
    expect(screen.queryByRole('button', { name: /more/ })).not.toBeInTheDocument();
  });
});

describe('a terminal that does not open', () => {
  /** Opens the page, whose terminal ends with problem. */
  async function refused(problem: string, more: Record<string, unknown> = {}, setting: Setting = {}) {
    const page = openPage({ ticket: true, ...setting });
    const s = await socket();
    await says(() => s.accept());
    await says(() => s.say({ type: 'ended', reason: 'not-opened', problem, ...more }));
    return { ...page, s };
  }

  it('shows both keys where the server has another one, and the way to confirm it', async () => {
    const { user } = await refused('host-key', {
      message:
        'The server shows another key than the one meshi knows. If you reinstalled it, set its login and confirm the new key. If not, do not go on.',
      hostKey: KEY_B,
      knownHostKey: KEY_A,
    });
    const why = await screen.findByTestId('terminal-stood');
    expect(why).toHaveTextContent('If you reinstalled it, set its login and confirm the new key. If not, do not go on.');
    expect(why).not.toHaveTextContent('unless you know why');
    expect(within(why).getByTestId('host-keys')).toHaveTextContent(`It shows${KEY_B}meshi knows${KEY_A}`);
    expect(within(why).queryByRole('button', { name: 'Try again' })).not.toBeInTheDocument();
    await user.click(within(why).getByRole('button', { name: 'Set login…' }));
    expect(await screen.findByRole('dialog', { name: /login/i })).toBeInTheDocument();
  });

  it('leads to an inspection where the server is not in the rescue system any more', async () => {
    const message = 'What answers is not the rescue system any more that the server waited in. Inspect it, so that meshi looks again.';
    await refused('host-key', { message, hostKey: KEY_B, knownHostKey: KEY_A }, { ssh: { whose: 'rescue' } });
    const why = await screen.findByTestId('terminal-stood');
    expect(why).toHaveTextContent(message);
    expect(why).not.toHaveTextContent('Do not go on');
    expect(within(why).getByRole('button', { name: 'Inspect' })).toBeEnabled();
    expect(within(why).queryByRole('button', { name: 'Set login…' })).not.toBeInTheDocument();
  });

  it.each([
    ['refused', 'The server refused the login.', ['Set login…', 'Try again']],
    ['too-many', 'You have too many terminals open.', ['Try again']],
    ['a-later-one', 'The terminal did not open, and meshi did not say why.', ['Try again']],
  ])('says why, and what helps: %s', async (problem, text, buttons) => {
    await refused(problem);
    const why = await screen.findByTestId('terminal-stood');
    expect(why).toHaveTextContent(text);
    expect(within(why).getAllByRole('button').map((b) => b.textContent)).toEqual(buttons);
  });

  it('opens at once with Try again, and does not go round by itself', async () => {
    const { user } = await refused('no-answer', { message: 'No answer on port 22 in 20 seconds.' });
    await screen.findByText('No answer on port 22 in 20 seconds.');
    expect(sockets).toHaveLength(1);
    await user.click(screen.getByRole('button', { name: 'Try again' }));
    await socket(1);
  });

  /** Answers with meshi's own answer, but not while test says otherwise. */
  const slow = () => {
    let hangs = false;
    return {
      hang: (on: boolean) => (hangs = on),
      host: http.get(`*/api/v1/hosts/default/${HOST}`, async () => {
        if (hangs) await new Promise(() => undefined);
      }),
    };
  };

  it('shows that it tries again, and opens one terminal for two clicks', async () => {
    const host = slow();
    const { user } = await refused('no-answer', {}, { overrides: [host.host] });
    const button = await screen.findByRole('button', { name: 'Try again' });
    host.hang(true);
    await user.dblClick(button);
    expect(button).toBeDisabled();
    expect(button).toHaveAttribute('aria-busy', 'true');
    expect(screen.getByText('Reading the host…')).toBeInTheDocument();
    expect(sockets).toHaveLength(1);
  });

  it.each(['Try again', 'Open again'])('does not wait for ever for a meshi that does not answer: %s', async (name) => {
    const host = slow();
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'], shouldAdvanceTime: true });
    try {
      let user: UserEvent;
      if (name === 'Try again') ({ user } = await refused('no-answer', {}, { overrides: [host.host] }));
      else {
        const page = await openShell({ overrides: [host.host] });
        user = page.user;
        await says(() => page.s.say({ type: 'ended', reason: 'exited' }));
      }
      const button = await screen.findByRole('button', { name });
      host.hang(true);
      await user.click(button);
      await act(() => vi.advanceTimersByTimeAsync(READ_MS + 500));
      expect(screen.getByText('meshi cannot be reached now. Look at the network of this computer, then try again.')).toHaveRole('alert');
      expect(button).toBeEnabled();
      expect(sockets).toHaveLength(1);
      host.hang(false);
      await user.click(button);
      await socket(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it('asks for a new code where the ticket ran out, and sends that ticket no more', async () => {
    const { user, s } = await refused('factor', { factor: 'code', message: 'Your second factor is too old.' });
    expect(await screen.findByTestId('terminal-note')).toHaveTextContent('Your second factor is too old.');
    await typeCode(user);
    await user.click(openButton());
    const second = await socket(1);
    await says(() => second.accept());
    expect(second.messages()[0]?.ticket).not.toBe(s.messages()[0]?.ticket);
  });

  it('says nothing more to a page that was closed while meshi was asked', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'], shouldAdvanceTime: true });
    try {
      let asked = false;
      const { unmount } = openPage({
        overrides: [
          http.post('*/api/v1/session/factor', () => {
            asked = true;
            return new Promise<never>(() => undefined);
          }),
        ],
      });
      await waitFor(() => expect(asked).toBe(true));
      unmount();
      // As after the last test of a file. A page that still says something makes React look
      // for the window: nobody catches that error, and vitest fails for it.
      vi.stubGlobal('window', undefined);
      await vi.advanceTimersByTimeAsync(READ_MS + 500);
    } finally {
      vi.useRealTimers();
    }
  });

  it('blames a proxy only where an ordinary request gets through', async () => {
    const { unmount } = openPage({ ticket: true });
    const s = await socket();
    await says(() => s.cut());
    expect(await screen.findByTestId('terminal-stood')).toHaveTextContent('No connection. A proxy between you and meshi may not pass WebSockets.');
    unmount();

    let up = true;
    openPage({
      ticket: true,
      overrides: [http.get('*/api/v1/info', () => (up ? undefined : HttpResponse.error()))],
    });
    const second = await socket(1);
    up = false;
    await says(() => second.cut());
    expect(await screen.findByTestId('terminal-stood')).toHaveTextContent('meshi cannot be reached now.');
  });

  it.each<[string, HttpResponse<string>, string]>([
    ['a proxy answers for a meshi that is not there', new HttpResponse('Bad Gateway', { status: 502 }), 'meshi cannot be reached now.'],
    ['meshi cannot check the session', apiError(503, 'auth_unavailable', 'meshi cannot check sign-ins now.') as HttpResponse<string>, 'meshi cannot check your session now. Try again in a moment.'],
  ])('does not blame a proxy for WebSockets where %s', async (_, answer, text) => {
    let up = true;
    openPage({ ticket: true, overrides: [http.get('*/api/v1/info', () => (up ? undefined : answer.clone()))] });
    const s = await socket();
    up = false;
    await says(() => s.cut());
    const why = await screen.findByTestId('terminal-stood');
    expect(why).toHaveTextContent(text);
    expect(why).not.toHaveTextContent('WebSockets');
  });

  it('says that the right is gone, where that is why', async () => {
    const { state } = openPage({ ticket: true });
    const s = await socket();
    state.auth.cookie!.roles = [{ role: 'viewer', namespaces: ['*'], bindings: ['viewers'] }];
    await says(() => s.cut());
    expect(await screen.findByTestId('terminal-barred')).toHaveTextContent('You may not open terminals on this host.');
  });

  it('says that terminals were turned off, where that is why', async () => {
    const { state } = openPage({ ticket: true });
    const s = await socket();
    state.terminal = false;
    await says(() => s.cut());
    expect(await screen.findByText(/Terminals were turned off/)).toBeInTheDocument();
  });
});

describe('a server whose key meshi does not know', () => {
  it('is asked for it without a login and without a code', async () => {
    const { state } = openPage({ ssh: { hostKey: '', lookedAt: false } });
    const s = await socket();
    await says(() => s.accept());
    expect(s.messages()).toEqual([{ type: 'open', login: '', looked: false, confirm: '', ticket: '', page: '', cols: 80, rows: 24 }]);
    expect(state.auth.proofs).toEqual([]);
    await says(() =>
      s.say({
        type: 'ended',
        reason: 'not-opened',
        problem: 'no-ssh',
        message: 'This server does not accept SSH, so there is no terminal for it. Some systems have no SSH at all, Talos for example: use talosctl there.',
      }),
    );
    expect(await screen.findByTestId('terminal-stood')).toHaveTextContent('use talosctl there.');
    expect(screen.queryByLabelText('Code from your authenticator app')).not.toBeInTheDocument();
  });

  it('is inspected from here, and the page goes on with the key', async () => {
    const { user, change, queryClient } = openPage({ ssh: { hostKey: '', lookedAt: false } });
    const s = await socket();
    await says(() => s.accept());
    await says(() => s.say({ type: 'ended', reason: 'not-opened', problem: 'no-host-key', message: 'meshi has not logged in to this server yet. Inspect it first.' }));
    await user.click(await screen.findByRole('button', { name: 'Inspect' }));
    expect(await screen.findByText(/meshi inspects the server now/)).toBeInTheDocument();
    change({ ssh: sshOf({ lookedAt: false }) });
    await act(() => queryClient.invalidateQueries());
    expect(await screen.findByTestId('terminal-key')).toHaveTextContent(KEY_A);
  });

  it('never gives a shell that way', async () => {
    openPage({ ssh: { hostKey: '', lookedAt: false } });
    const s = await socket();
    await says(() => s.accept());
    await says(() => s.opened());
    expect(s.closed).toBe(true);
    expect(screen.queryByTestId('terminal')).not.toBeInTheDocument();
  });
});

describe('a host with something in the way', () => {
  it('says it in place of the form, asks for nothing, and goes on when it is over', async () => {
    const { state, change, queryClient } = openPage({
      ticket: true,
      ssh: { terminalProblem: 'operation', terminalMessage: 'An install, asked for by alice, is under way: wait for it.' },
    });
    const why = await screen.findByTestId('terminal-blocked');
    expect(why).toHaveTextContent('An install, asked for by alice, is under way: wait for it. This page goes on when it is over.');
    expect(within(why).getByRole('link', { name: 'Go to the host' })).toHaveAttribute('href', `/hosts/default/${HOST}`);
    expect(state.auth.proofs).toEqual([]);
    change({ ssh: sshOf({ hostKey: KEY_B, lookedAt: false }) });
    await act(() => queryClient.invalidateQueries());
    expect(await screen.findByTestId('terminal-key')).toHaveTextContent(KEY_B);
    expect(sockets).toEqual([]);
  });

  it('leads to its login where there is nothing to log in with', async () => {
    openPage({ ssh: { terminalProblem: 'no-login', terminalMessage: 'The account has no SSH settings.', hostKey: '', lookedAt: false } });
    const why = await screen.findByTestId('terminal-blocked');
    expect(within(why).getByRole('button', { name: 'Set login…' })).toBeEnabled();
    expect(sockets).toEqual([]);
  });

  it('leads to no login where the rescue system would take none', async () => {
    const terminalMessage = "meshi has nothing to log in with: the rescue system that the server waits in lets in the account's key only, and the account has none.";
    openPage({ ssh: { whose: 'rescue', terminalProblem: 'no-login', terminalMessage } });
    const why = await screen.findByTestId('terminal-blocked');
    expect(why).toHaveTextContent(`${terminalMessage} Add an SSH key in the account's settings.`);
    expect(within(why).queryByRole('button')).not.toBeInTheDocument();
    expect(within(why).getByRole('link', { name: 'Go to the host' })).toBeInTheDocument();
  });

  it('keeps the text of a terminal that an operation ended', async () => {
    const { s, change, queryClient } = await openShell();
    change({
      ssh: sshOf({ terminalProblem: 'operation', terminalMessage: 'An install is under way.' }),
      lastOperation: { action: 'install', state: 'Running' } as unknown as Operation,
    });
    await says(() => s.say({ type: 'ended', reason: 'host-changed', message: 'An install began on this server, asked for by alice.' }));
    await act(() => queryClient.invalidateQueries());
    expect(screen.getByTestId('terminal-end')).toHaveTextContent('An install began on this server');
    expect(screen.getByTestId('terminal')).toBeInTheDocument();
  });
});

describe('somebody who cannot have a terminal', () => {
  it.each<[string, Setting, string]>([
    ['who may not', { as: 'bob' }, 'It takes the permission hosts.shell, which the role admin has.'],
    ['who may elsewhere only', { as: 'otto' }, 'You may not open terminals on this host.'],
    ['while they are off', { prepare: (s) => void (s.terminal = false) }, 'Terminals are turned off.'],
    ['for a host in the archive', { change: { phase: 'Archived', ssh: null } }, 'This host is in the archive'],
    ['with the answer of an older meshi', { change: { ssh: undefined } }, 'an update is under way'],
  ])('reads why: %s', async (_, setting, text) => {
    openPage({ ticket: true, ...setting });
    expect(await screen.findByText(new RegExp(text.replace(/[.()]/g, '\\$&')))).toBeInTheDocument();
    expect(sockets).toEqual([]);
    expect(screen.queryByLabelText('Code from your authenticator app')).not.toBeInTheDocument();
  });

  it('reads why behind a shared token', async () => {
    const state = createMockState();
    renderApp({ path: PAGE, state, overrides: [http.get('*/api/v1/info', () => undefined)] });
    expect(await screen.findByText(/nobody is behind a shared token/)).toBeInTheDocument();
    expect(sockets).toEqual([]);
  });

  it('reads why where meshi has no sign-in at all', async () => {
    const state = createMockState();
    renderApp({
      path: PAGE,
      state,
      token: null,
      overrides: [
        http.get('*/api/v1/info', () =>
          HttpResponse.json({ version: 'v0.1.0', role: 'admin', namespaces: ['default'], readOnly: false, defaultNamespace: 'default', authMode: 'none' }),
        ),
      ],
    });
    expect(await screen.findByText(/This meshi has no sign-in of its own \(auth mode none\)/)).toBeInTheDocument();
    expect(screen.queryByText(/shared token/)).not.toBeInTheDocument();
  });

  it('reads why where info has no word on terminals', async () => {
    openPage({
      overrides: [http.get('*/api/v1/info', () => HttpResponse.json({ version: 'v0.1.0-rc.5', role: 'admin', namespaces: ['default'], readOnly: false, defaultNamespace: 'default' }))],
    });
    expect(await screen.findByText(/Terminals are turned off/)).toBeInTheDocument();
  });

  it('reads that the host is not there', async () => {
    openPage({ prepare: (s) => void (s.hosts = s.hosts.filter((h) => h.name !== HOST)) });
    expect(await screen.findByText(/This host is not in meshi/)).toBeInTheDocument();
  });

  it.each([
    ['no_app', 'You have no authenticator app in meshi.', 'Set up an app…'],
    ['too_many_codes', 'Too many wrong codes.', 'Sign out and in again'],
    ['provider', 'Your provider tells of no second factor.', null],
    ['no_max_auth_age', 'The provider has no maxAuthAge.', null],
    ['long_max_auth_age', 'The provider’s maxAuthAge is too long.', null],
    ['a_later_one', 'It does not go today.', null],
  ])('without a second factor reads what helps: %s', async (reason, message, button) => {
    openPage({ overrides: [http.post('*/api/v1/session/factor', () => apiError(403, 'second_factor_unavailable', message, { reason }))] });
    const why = await screen.findByTestId('no-factor');
    expect(why).toHaveTextContent('You cannot open a terminal, since meshi cannot check your second factor.');
    expect(why).toHaveTextContent(message);
    expect(screen.queryByRole('button', { name: 'Open' })).not.toBeInTheDocument();
    if (button) expect(within(why).getByRole('button', { name: button })).toBeEnabled();
    else expect(within(why).queryByRole('button')).not.toBeInTheDocument();
  });

  it('from a provider reads what another sign-in ends, and comes back to this page', async () => {
    openPage({
      as: 'carol',
      prepare: (s) => {
        const [alice, carol] = ['alice', 'carol'].map((name) => s.auth.users.find((u) => u.name === name)!);
        carol!.roles = alice!.roles;
      },
      overrides: [http.post('*/api/v1/session/factor', () => apiError(403, 'second_factor_unavailable', 'Your sign-in is too old.', { reason: 'sign_in' }))],
    });
    const again = await screen.findByTestId('sign-in-again');
    expect(again).toHaveTextContent('That ends the terminals you have open');
    expect(await within(again).findByRole('link', { name: 'Sign in with Google' })).toHaveAttribute('href', expect.stringMatching(/^\/auth\/login\/google\?/));
    expect(screen.queryByRole('button', { name: 'Open' })).not.toBeInTheDocument();
  });
});

describe('the connections of a browser', () => {
  it('are left to the other tabs: no event stream here, and one again on the pages that show more', async () => {
    let streams = 0;
    const state = createMockState();
    state.terminal = true;
    Object.assign(hostOf(state), { ssh: sshOf({ lookedAt: false }) });
    const { router } = renderApp({
      path: PAGE,
      signedInAs: 'alice',
      state,
      live: true,
      overrides: [
        http.get('*/api/v1/events', () => {
          streams++;
          return new HttpResponse(new ReadableStream({ start: () => undefined }), { headers: { 'Content-Type': 'text/event-stream' } });
        }),
      ],
    });
    await form();
    expect(streams).toBe(0);
    act(() => void router.navigate(`/hosts/default/${HOST}`));
    await waitFor(() => expect(streams).toBe(1));
  });
});

describe('an end of the session', () => {
  it('leads to the sign-in page', async () => {
    const { s, state } = await openShell();
    state.auth.cookie = null;
    await says(() => s.say({ type: 'ended', reason: 'session-ended' }));
    expect(await screen.findByRole('form', { name: 'Sign in' })).toBeInTheDocument();
    expect(screen.queryByTestId('terminal')).not.toBeInTheDocument();
  });
});
