// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { QueryClient } from '@tanstack/react-query';
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { delay, http, HttpResponse } from 'msw';
import { describe, expect, it, vi } from 'vitest';
import type { AcquisitionState, HostDetail, HostLogin, PermissionMap, Session } from '../../api/types';
import { createMockState, mutations, takeUpOperation, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { OTHER_KEY, SERVER_KEY } from '../../test/mockLogin';
import { renderApp } from '../../test/render';

// worker-07: Robot, its account has an SSH key.
const ROBOT = 'robot-main-2345678';
// edge-1: Cloud, its account has no SSH settings.
const CLOUD = 'cloud-main-41000002';

const ARCHIVED = 'robot-main-2345601';

const TITLES: Record<string, string> = { [ROBOT]: 'worker-07', [CLOUD]: 'edge-1', [ARCHIVED]: 'legacy-01' };
const api = (name: string, rest: string) => `/api/v1/hosts/default/${name}/${rest}`;

const PASSWORD = 'example-password-1';
const PRIVATE_KEY = '-----BEGIN OPENSSH PRIVATE KEY-----\nexample-not-a-real-key\n-----END OPENSSH PRIVATE KEY-----';

const own = (over: Partial<HostLogin> = {}): HostLogin => ({ auth: 'Password', user: 'admin', port: 2222, hostKey: SERVER_KEY, ...over });

const hostIn = (state: MockState, name: string): HostDetail => state.hosts.find((h) => h.name === name)!;

/** A state with one host changed. */
function withHost(name: string, change: Partial<HostDetail>): MockState {
  const state = createMockState();
  Object.assign(hostIn(state, name), change);
  return state;
}

/** edge-1 as an ISP hands a server over: nobody can log in to it, so it waits. */
const handedOver = () => withHost(CLOUD, { phase: 'Pending', acquisition: { state: 'waiting', message: 'the account has no SSH settings', arrival: '' } });

/** GET /api/v1/session for the admin token, answering these permissions instead of the token's. */
const sessionWith = (permissions: PermissionMap) =>
  http.get('*/api/v1/session', () =>
    HttpResponse.json<Session>({
      principal: { name: 'token:admin', kind: 'Token', method: 'token', mfa: false, authTime: null },
      session: null,
      permissions,
      roles: [],
    }),
  );

type Options = Parameters<typeof renderApp>[0];

async function openHost(name: string, opts: Options = {}) {
  const r = renderApp({ path: `/hosts/default/${name}`, ...opts });
  await screen.findByRole('heading', { level: 1, name: TITLES[name] });
  return r;
}

const inspection = () => within(screen.getByTestId('inspection-panel'));
const acquisition = () => within(screen.getByTestId('acquisition-panel'));
const dialog = () => within(screen.getByRole('dialog', { name: /^Login for/ }));
const serverKey = () => dialog().getByTestId('server-key');
const keyIs = (state: string) => waitFor(() => expect(serverKey()).toHaveAttribute('data-state', state));
const field = (name: string) => dialog().getByRole('textbox', { name });
/** A password field has no role. */
const passwordField = () => dialog().getByLabelText('Password', { selector: 'input:not([type=radio])' });
const saveButton = () => dialog().getByRole('button', { name: /^(Trust this key|Save)/ });

/** Opens the dialog of the panel SSH inspection. */
async function openDialog(name: string, opts: Options = {}) {
  const r = await openHost(name, opts);
  await r.user.click(await inspection().findByRole('button', { name: /^(Set|Change) login…$/ }));
  return r;
}

/** That no request changed anything, also none that is on its way. */
async function nothingSent(state: MockState) {
  await delay(20);
  expect(mutations(state)).toEqual([]);
}

/** The ports whose host key was read, in their order. */
const portsRead = (state: MockState) =>
  state.requests.filter((r) => r.path.endsWith('/login/host-key')).map((r) => (r.body as { port: number }).port);

/** Whether anything the queries and mutations keep holds a text. */
const cached = (qc: QueryClient, text: string) =>
  JSON.stringify([
    qc.getQueryCache().getAll().map((q) => q.state),
    qc.getMutationCache().getAll().map((m) => m.state),
  ]).includes(text);

async function savePassword(user: UserEvent) {
  await keyIs('new');
  await user.type(passwordField(), PASSWORD);
  await user.click(saveButton());
}

describe('the login of a server just handed over', () => {
  it('takes the password and nothing else: Enter trusts the key above it, and meshi acquires the host', async () => {
    const { user, state } = await openHost(CLOUD, { state: handedOver() });
    await user.click(acquisition().getByRole('button', { name: 'Enter login…' }));
    expect(screen.getByRole('dialog', { name: 'Login for edge-1' })).toHaveTextContent('cloud-main, server 41000002');
    expect(field('User')).toHaveValue('root');
    expect(field('Port')).toHaveValue('22');
    expect(passwordField()).toHaveFocus();
    expect(dialog().getByText(/must be changed at the first login does not work here/)).toBeInTheDocument();
    await keyIs('new');
    expect(serverKey()).toHaveTextContent(`ECDSA${SERVER_KEY}`);
    expect(serverKey()).toHaveTextContent('Nobody has confirmed this key yet.');
    expect(serverKey()).toHaveTextContent('meshi sends the password to this key only.');
    expect(saveButton()).toHaveTextContent('Trust this key and log in');
    // Whoever hears the button hears the key that it trusts.
    expect(saveButton()).toHaveAccessibleDescription(expect.stringContaining(SERVER_KEY));

    await user.keyboard(`${PASSWORD}{Enter}`);
    expect(await screen.findByText('Login saved')).toBeInTheDocument();
    expect(screen.getByText('edge-1: Acquire requested, the operation runs in the background.')).toBeInTheDocument();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(mutations(state)).toEqual([
      { method: 'PUT', path: api(CLOUD, 'login'), body: { auth: 'Password', user: 'root', port: 22, password: PASSWORD, hostKey: SERVER_KEY } },
      { method: 'POST', path: api(CLOUD, 'actions'), body: { action: 'acquire' } },
    ]);
    expect(portsRead(state)).toEqual([22]);
    expect(inspection().getByTestId('host-login')).toHaveTextContent("this server's own: root, port 22, password");
  });

  it.each<[AcquisitionState, string]>([
    ['waiting', 'acquire'],
    ['failed', 'acquire'],
    ['ruledOut', 'acquire'],
    ['acquired', 'inspect'],
    ['notRequired', 'inspect'],
  ])('asks for the operation that a host needs whose acquisition is %s: %s', async (acquisitionState, action) => {
    const { user, state } = await openDialog(CLOUD, { state: withHost(CLOUD, { acquisition: { state: acquisitionState, message: '', arrival: '' } }) });
    await savePassword(user);
    await screen.findByText('Login saved');
    expect(mutations(state)[1]?.body).toEqual({ action });
  });

  it('says that the login is saved when the operation after it is refused', async () => {
    const { user, state } = await openDialog(CLOUD, {
      state: handedOver(),
      overrides: [
        http.post('*/api/v1/hosts/:ns/:name/actions', () =>
          HttpResponse.json({ error: { code: 'conflict', message: 'account cloud-main is paused' } }, { status: 409 }),
        ),
      ],
    });
    await savePassword(user);
    expect(await screen.findByText('The login is saved. Acquire was refused: account cloud-main is paused')).toBeInTheDocument();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(screen.queryByText('Login saved')).not.toBeInTheDocument();
    expect(hostIn(state, CLOUD).login).toMatchObject({ auth: 'Password', hostKey: SERVER_KEY });
    expect(inspection().getByTestId('host-login')).toBeInTheDocument();
  });

  it('only stores the login for people who may not have meshi log in', async () => {
    const { user, state } = await openDialog(CLOUD, {
      state: handedOver(),
      overrides: [sessionWith({ default: ['inventory.read', 'hosts.update'] })],
    });
    await keyIs('new');
    expect(saveButton()).toHaveTextContent('Trust this key and save');
    await savePassword(user);
    await screen.findByText('Login saved');
    expect(mutations(state).map((r) => r.method)).toEqual(['PUT']);
  });
});

describe("the server's host key in the login dialog", () => {
  it('keeps the button off while the key is read', async () => {
    const { user, state } = await openDialog(CLOUD, {
      overrides: [http.post('*/login/host-key', async () => void (await delay('infinite')))],
    });
    expect(serverKey()).toHaveTextContent("Reading the server's host key…");
    expect(saveButton()).toBeDisabled();
    expect(saveButton()).toHaveTextContent('Save and log in');
    await user.type(passwordField(), `${PASSWORD}{Enter}`);
    await nothingSent(state);
  });

  it('says of a new key what a login without a password does with it', async () => {
    const { user, state } = await openDialog(CLOUD);
    await keyIs('new');
    await user.click(dialog().getByRole('radio', { name: 'Private key' }));
    expect(serverKey()).toHaveTextContent('meshi logs in only to this key from now on.');
    expect(serverKey()).not.toHaveTextContent('sends the password');
    await user.click(field('Private key'));
    await user.paste(PRIVATE_KEY);
    await user.click(saveButton());
    await screen.findByText('Login saved');
    expect(mutations(state)[0]?.body).toEqual({ auth: 'Key', user: 'root', port: 22, sshPrivateKey: `${PRIVATE_KEY}\n`, hostKey: SERVER_KEY });
  });

  it('takes the key that meshi knows without a question', async () => {
    const state = withHost(ROBOT, { login: own({ auth: 'AccountKey' }) });
    const { user } = await openDialog(ROBOT, { state });
    await keyIs('known');
    expect(serverKey()).toHaveTextContent('meshi knows this key.');
    expect(dialog().queryByRole('checkbox')).not.toBeInTheDocument();
    expect(saveButton()).toHaveTextContent('Save and log in');
    await user.click(saveButton());
    await screen.findByText('Login saved');
    expect(mutations(state)[0]?.body).toEqual({ auth: 'AccountKey', user: 'admin', port: 2222, hostKey: SERVER_KEY });
  });

  it('calls the button Save where nothing is said of a key, and nobody logs in', async () => {
    await openDialog(ROBOT, {
      state: withHost(ROBOT, { login: own({ auth: 'AccountKey' }) }),
      overrides: [sessionWith({ default: ['inventory.read', 'hosts.update'] })],
    });
    await keyIs('known');
    expect(saveButton().textContent).toBe('Save');
  });

  it('takes another key than the known one only from somebody who says why', async () => {
    const state = withHost(ROBOT, { login: own({ port: 22, hostKey: OTHER_KEY }) });
    const { user } = await openDialog(ROBOT, { state });
    await keyIs('changed');
    expect(serverKey()).toHaveTextContent(`The server shows another key than meshi knows (${OTHER_KEY}). That is right after a reinstall.`);
    expect(saveButton()).toHaveTextContent('Trust this key and log in');
    await user.type(passwordField(), PASSWORD);
    expect(saveButton()).toBeDisabled();
    await user.keyboard('{Enter}');
    await nothingSent(state);

    const tick = dialog().getByRole('checkbox', { name: 'The server was reinstalled or replaced: trust this key' });
    await user.click(tick);
    expect(saveButton()).toBeEnabled();
    await user.click(tick);
    expect(saveButton()).toBeDisabled();
    await user.click(tick);
    await user.click(saveButton());
    await screen.findByText('Login saved');
    expect(mutations(state)[0]?.body).toMatchObject({ hostKey: SERVER_KEY });
  });

  it('forgets the tick when the server shows yet another key', async () => {
    const third = `SHA256:${'A'.repeat(43)}`;
    const state = withHost(ROBOT, { login: own({ port: 22, hostKey: OTHER_KEY }) });
    state.logins.ports[`default/${ROBOT}:2200`] = { hostKey: third, keyType: 'ssh-ed25519' };
    const { user } = await openDialog(ROBOT, { state });
    await keyIs('changed');
    await user.click(dialog().getByRole('checkbox'));
    await user.clear(field('Port'));
    await user.type(field('Port'), '2200');
    await user.tab();
    await waitFor(() => expect(serverKey()).toHaveTextContent(`ED25519${third}`));
    expect(dialog().getByRole('checkbox')).not.toBeChecked();
    expect(saveButton()).toBeDisabled();
  });

  it('sends no password without a key, says why there is none, and reads it again', async () => {
    const state = handedOver();
    const port = `default/${CLOUD}:22`;
    state.logins.ports[port] = { problem: 'nothing answered on port 22 within 10 seconds' };
    const { user } = await openDialog(CLOUD, { state });
    await keyIs('unread');
    expect(serverKey()).toHaveTextContent('The key could not be read: nothing answered on port 22 within 10 seconds.');
    expect(serverKey()).toHaveTextContent("A password needs the server's host key.");
    expect(saveButton()).toBeDisabled();
    expect(saveButton()).toHaveAccessibleDescription("A password needs the server's host key.");
    await user.type(passwordField(), `${PASSWORD}{Enter}`);
    // Not even where something else than the button sends the form.
    fireEvent.submit(passwordField().closest('form')!);
    await nothingSent(state);

    delete state.logins.ports[port];
    await user.click(within(serverKey()).getByRole('button', { name: 'Read again' }));
    await keyIs('new');
    expect(portsRead(state)).toEqual([22, 22]);
    // The button is gone: the focus is still in the dialog.
    expect(serverKey()).toHaveFocus();
    expect(passwordField()).toHaveValue(PASSWORD);
    expect(saveButton()).toBeEnabled();
  });

  it('takes no press for the consent to a key that came up under it', async () => {
    const state = handedOver();
    state.logins.ports[`default/${CLOUD}:2222`] = { hostKey: OTHER_KEY, keyType: 'ssh-rsa' };
    state.logins.ports[`default/${CLOUD}:2223`] = { hostKey: SERVER_KEY, keyType: 'ecdsa-sha2-nistp256' };
    const { user } = await openDialog(CLOUD, { state });
    await keyIs('new');
    await user.type(passwordField(), PASSWORD);
    // The way to the button leaves the port's field, which reads another key.
    await user.clear(field('Port'));
    await user.type(field('Port'), '2222');
    await user.pointer({ keys: '[MouseLeft>]', target: saveButton() });
    await waitFor(() => expect(serverKey()).toHaveTextContent(OTHER_KEY));
    // The button that was pressed is gone, and the focus is still in the dialog.
    await waitFor(() => expect(serverKey()).toHaveFocus());
    await user.pointer({ keys: '[/MouseLeft]', target: saveButton() });
    await nothingSent(state);

    // The same key on another port: nobody was asked about that port.
    await user.clear(field('Port'));
    await user.type(field('Port'), '2223');
    await user.tab();
    await waitFor(() => expect(serverKey()).toHaveTextContent(SERVER_KEY));
    await user.clear(field('Port'));
    await user.type(field('Port'), '22');
    const before = saveButton();
    await user.pointer({ keys: '[MouseLeft>]', target: before });
    await waitFor(() => expect(portsRead(state)).toEqual([22, 2222, 2223, 22]));
    await keyIs('new');
    expect(saveButton()).not.toBe(before);
    await user.pointer({ keys: '[/MouseLeft]', target: saveButton() });
    await nothingSent(state);

    // A press that begins on the key agrees to it.
    await user.click(saveButton());
    await screen.findByText('Login saved');
    expect(mutations(state)[0]?.body).toMatchObject({ port: 22, hostKey: SERVER_KEY });
  });

  it('takes no press that began before the key was there', async () => {
    let answer: () => void = () => undefined;
    const { user, state } = await openDialog(CLOUD, {
      state: handedOver(),
      overrides: [
        http.post('*/login/host-key', async () => {
          await new Promise<void>((done) => (answer = done));
          return HttpResponse.json({ address: '203.0.113.5', port: 22, hostKey: SERVER_KEY, keyType: 'ssh-rsa', known: '', problem: '' });
        }),
      ],
    });
    await user.type(passwordField(), PASSWORD);
    await user.pointer({ keys: '[MouseLeft>]', target: saveButton() });
    answer();
    await keyIs('new');
    await user.pointer({ keys: '[/MouseLeft]', target: saveButton() });
    await nothingSent(state);
  });

  it('takes the second press of a double click for no consent either', async () => {
    const { user, state } = await openDialog(CLOUD, { state: handedOver() });
    await keyIs('new');
    await user.type(passwordField(), PASSWORD);
    fireEvent.click(saveButton(), { detail: 2 });
    await nothingSent(state);
    fireEvent.click(saveButton(), { detail: 1 });
    await screen.findByText('Login saved');
  });

  it('shows a new key that is out of sight before it trusts it', async () => {
    const { user, state } = await openDialog(CLOUD, { state: handedOver() });
    await keyIs('new');
    const box = (el: Element, top: number, bottom: number) => vi.spyOn(el, 'getBoundingClientRect').mockReturnValue({ top, bottom } as DOMRect);
    // A low screen: the key is below what shows of the dialog.
    box(screen.getByRole('dialog'), 16, 500);
    const at = box(serverKey(), 420, 540);
    const scroll = vi.fn(() => at.mockReturnValue({ top: 200, bottom: 320 } as DOMRect));
    serverKey().scrollIntoView = scroll;
    await user.type(passwordField(), `${PASSWORD}{Enter}`);
    expect(scroll).toHaveBeenCalledOnce();
    expect(serverKey()).toHaveFocus();
    // Whoever holds Enter, or presses it twice, has not agreed yet.
    await user.keyboard('{Enter}');
    await nothingSent(state);
    await user.click(saveButton());
    await screen.findByText('Login saved');
    expect(scroll).toHaveBeenCalledOnce();
    expect(mutations(state)[0]?.body).toMatchObject({ hostKey: SERVER_KEY });
  });

  it('asks once, also where the key does not fit on the screen', async () => {
    const { user, state } = await openDialog(CLOUD, { state: handedOver() });
    await keyIs('new');
    vi.spyOn(screen.getByRole('dialog'), 'getBoundingClientRect').mockReturnValue({ top: 16, bottom: 100 } as DOMRect);
    vi.spyOn(serverKey(), 'getBoundingClientRect').mockReturnValue({ top: 0, bottom: 150 } as DOMRect);
    await user.type(passwordField(), PASSWORD);
    await user.click(saveButton());
    await nothingSent(state);
    await user.click(saveButton());
    await screen.findByText('Login saved');
  });

  it('keeps the key that somebody confirmed where the server shows none now', async () => {
    const state = withHost(ROBOT, { login: own({ auth: 'AccountKey', port: 22, hostKey: OTHER_KEY }), inspection: null });
    state.logins.ports[`default/${ROBOT}:22`] = { problem: 'the server refuses connections on port 22' };
    const { user } = await openDialog(ROBOT, { state });
    await keyIs('unread');
    expect(serverKey()).toHaveTextContent(
      `You can save the login without it. The key that was confirmed for this login stays, and meshi logs in to no other: ${OTHER_KEY}`,
    );
    expect(serverKey()).not.toHaveTextContent('the first one it sees');
    await user.clear(field('User'));
    await user.type(field('User'), 'root');
    expect(saveButton().textContent).toBe('Save');
    await user.click(saveButton());
    await screen.findByText('Login saved');
    expect(mutations(state)).toEqual([
      { method: 'PUT', path: api(ROBOT, 'login'), body: { auth: 'AccountKey', user: 'root', port: 22, hostKey: OTHER_KEY } },
    ]);
  });

  it('stores a login with a key of a server that shows none, and does not log in', async () => {
    const state = handedOver();
    state.logins.ports[`default/${CLOUD}:22`] = { problem: 'the server refuses connections on port 22' };
    const { user } = await openDialog(CLOUD, { state });
    await keyIs('unread');
    await user.click(dialog().getByRole('radio', { name: 'Private key' }));
    expect(serverKey()).toHaveTextContent(
      'You can save the login without it. meshi then trusts the key it knows of this server, or else the first one it sees.',
    );
    expect(saveButton().textContent).toBe('Save');
    await user.click(field('Private key'));
    await user.paste(PRIVATE_KEY);
    await user.click(saveButton());
    await screen.findByText('Login saved');
    expect(mutations(state)).toEqual([
      { method: 'PUT', path: api(CLOUD, 'login'), body: { auth: 'Key', user: 'root', port: 22, sshPrivateKey: `${PRIVATE_KEY}\n` } },
    ]);
  });

  it('shows a refusal to read the key as a key that is not read', async () => {
    await openDialog(CLOUD, {
      overrides: [
        http.post('*/login/host-key', () =>
          HttpResponse.json({ error: { code: 'unavailable', message: 'too many host keys are being read at once: try again' } }, { status: 503 }),
        ),
      ],
    });
    await keyIs('unread');
    expect(serverKey()).toHaveTextContent('too many host keys are being read at once: try again');
    expect(saveButton()).toBeDisabled();
  });

  it('reads the key of another port once the field is left, and before Enter in it saves', async () => {
    const state = handedOver();
    state.logins.ports[`default/${CLOUD}:2222`] = { hostKey: OTHER_KEY, keyType: 'ssh-rsa' };
    const { user } = await openDialog(CLOUD, { state });
    await keyIs('new');
    await user.type(passwordField(), PASSWORD);
    await user.clear(field('Port'));
    await user.type(field('Port'), '2222');
    expect(portsRead(state)).toEqual([22]);
    await user.keyboard('{Enter}');
    await waitFor(() => expect(serverKey()).toHaveTextContent(`RSA${OTHER_KEY}`));
    expect(portsRead(state)).toEqual([22, 2222]);
    await nothingSent(state);

    await user.clear(field('Port'));
    await user.type(field('Port'), '22');
    await user.tab();
    await waitFor(() => expect(serverKey()).toHaveTextContent(SERVER_KEY));
    // Read anew: what the port showed before may be old.
    expect(portsRead(state)).toEqual([22, 2222, 22]);

    // No port: nothing is read, and the field says so.
    await user.clear(field('Port'));
    await user.type(field('Port'), '70000');
    await user.tab();
    await user.click(saveButton());
    expect(field('Port')).toHaveAccessibleDescription('must be between 1 and 65535');
    expect(field('Port')).toHaveFocus();
    expect(portsRead(state)).toEqual([22, 2222, 22]);
    await nothingSent(state);
  });
});

describe('the form of the login dialog', () => {
  it('fills a login that is there, but not its password, which every change needs', async () => {
    const state = withHost(ROBOT, { login: own() });
    const { user } = await openDialog(ROBOT, { state });
    expect(field('User')).toHaveValue('admin');
    expect(field('Port')).toHaveValue('2222');
    expect(dialog().getByRole('radio', { name: 'Password' })).toBeChecked();
    expect(passwordField()).toHaveValue('');
    expect(dialog().getByText('Set. Type it again to change anything here.')).toBeInTheDocument();
    await keyIs('known');
    expect(portsRead(state)).toEqual([2222]);
    await user.clear(field('User'));
    await user.type(field('User'), 'root');
    await user.click(saveButton());
    expect(passwordField()).toHaveAccessibleDescription('enter the password');
    expect(passwordField()).toHaveFocus();
    await nothingSent(state);
    // Nothing is set for the other ways.
    await user.click(dialog().getByRole('radio', { name: 'Private key' }));
    expect(dialog().queryByText(/^Set\./)).not.toBeInTheDocument();
  });

  it("offers the account's key only where the account has one", async () => {
    const { unmount } = await openDialog(CLOUD);
    expect(await dialog().findByText('The account has no SSH key.')).toBeInTheDocument();
    expect(dialog().getByRole('radio', { name: "The account's key" })).toBeDisabled();
    unmount();

    const { user, state } = await openDialog(ROBOT);
    await keyIs('new');
    await user.click(dialog().getByRole('radio', { name: "The account's key" }));
    expect(dialog().queryByText('The account has no SSH key.')).not.toBeInTheDocument();
    await user.clear(field('User'));
    await user.type(field('User'), 'admin');
    await user.click(saveButton());
    await screen.findByText('Login saved');
    expect(mutations(state)[0]?.body).toEqual({ auth: 'AccountKey', user: 'admin', port: 22, hostKey: SERVER_KEY });
  });

  it('shows a refusal at the field it names, and the rest above the form', async () => {
    const refuse = (status: number, code: string, message: string) =>
      http.put('*/api/v1/hosts/:ns/:name/login', () => HttpResponse.json({ error: { code, message } }, { status }), { once: true });
    const { user } = await openDialog(CLOUD, {
      overrides: [refuse(422, 'invalid', 'user: is reserved'), refuse(409, 'conflict', 'edge-1 has inspect, asked for by token:ci; wait for it')],
    });
    await savePassword(user);
    await waitFor(() => expect(field('User')).toHaveAccessibleDescription('is reserved'));
    expect(field('User')).toHaveFocus();
    expect(dialog().getAllByRole('alert').map((a) => a.textContent)).toEqual(['is reserved']);
    await user.click(saveButton());
    await dialog().findByText('edge-1 has inspect, asked for by token:ci; wait for it');
    expect(field('User')).not.toHaveAccessibleDescription();
    // What was typed is still there, for the next try.
    expect(passwordField()).toHaveValue(PASSWORD);
    await user.click(saveButton());
    expect(await screen.findByText('Login saved')).toBeInTheDocument();
  });

  it('stays open while the password is on its way', async () => {
    let answer: () => void = () => undefined;
    const { user, state } = await openDialog(CLOUD, {
      state: handedOver(),
      overrides: [
        http.put('*/api/v1/hosts/:ns/:name/login', async () => {
          await new Promise<void>((done) => (answer = done));
          return HttpResponse.json({ error: { code: 'conflict', message: 'not now' } }, { status: 409 });
        }),
      ],
    });
    await savePassword(user);
    await waitFor(() => expect(saveButton()).toHaveAttribute('aria-busy', 'true'));
    const box = screen.getByRole('dialog');
    // Escape, a click beside it, and its buttons.
    fireEvent(box, new Event('cancel', { cancelable: true }));
    fireEvent.mouseDown(box);
    expect(dialog().getByRole('button', { name: 'Close' })).toBeDisabled();
    expect(dialog().getByRole('button', { name: 'Cancel' })).toBeDisabled();
    expect(box).toBeInTheDocument();
    answer();
    // A refusal finds somebody who reads it.
    expect(await dialog().findByText('not now')).toBeInTheDocument();
    expect(state.hosts.find((h) => h.name === CLOUD)?.login).toBeNull();
    fireEvent(box, new Event('cancel', { cancelable: true }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });

  it('reads the host again after a refusal, as the login may be stored without its password', async () => {
    const state = handedOver();
    let answers = 0;
    let answer: () => void = () => undefined;
    const { user } = await openDialog(CLOUD, {
      state,
      overrides: [
        http.put('*/api/v1/hosts/:ns/:name/login', async () => {
          if (++answers > 1) await new Promise<void>((done) => (answer = done));
          Object.assign(hostIn(state, CLOUD), { login: own({ user: 'root', port: 22 }), inspectionConfigured: true });
          return HttpResponse.json({ error: { code: 'internal', message: 'the login of edge-1 is stored, its password is not: ask again' } }, { status: 500 });
        }),
      ],
    });
    await savePassword(user);
    const refusal = 'the login of edge-1 is stored, its password is not: ask again';
    await dialog().findByText(refusal);
    expect(await inspection().findByTestId('host-login')).toHaveTextContent("this server's own: root, port 22, password");
    // The refusal is of the last try, not of the one under way.
    await user.click(saveButton());
    await waitFor(() => expect(answers).toBe(2));
    expect(dialog().queryByText(refusal)).not.toBeInTheDocument();
    answer();
    await dialog().findByText(refusal);
  });

  it('closes with the page of its host: nothing typed for one goes to another', async () => {
    const { user, state, router } = await openHost(ROBOT);
    await act(() => router.navigate(`/hosts/default/${CLOUD}`));
    await screen.findByRole('heading', { level: 1, name: 'edge-1' });
    await user.click(await inspection().findByRole('button', { name: 'Set login…' }));
    await user.type(passwordField(), PASSWORD);
    // Back to a host that was read before: its page is there at once.
    await act(() => router.navigate(-1));
    await screen.findByRole('heading', { level: 1, name: 'worker-07' });
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    await user.click(await inspection().findByRole('button', { name: 'Set login…' }));
    expect(passwordField()).toHaveValue('');
    await nothingSent(state);
  });

  it('keeps the password nowhere once it closes', async () => {
    const { user, queryClient } = await openDialog(CLOUD, {
      overrides: [
        http.put('*/api/v1/hosts/:ns/:name/login', () => HttpResponse.json({ error: { code: 'conflict', message: 'not now' } }, { status: 409 }), {
          once: true,
        }),
      ],
    });
    await savePassword(user);
    await dialog().findByText('not now');
    await user.click(dialog().getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    await waitFor(() => expect(cached(queryClient, PASSWORD)).toBe(false));

    await user.click(inspection().getByRole('button', { name: 'Set login…' }));
    expect(passwordField()).toHaveValue('');
    await savePassword(user);
    await screen.findByText('Login saved');
    await waitFor(() => expect(cached(queryClient, PASSWORD)).toBe(false));
    expect(document.body.innerHTML).not.toContain(PASSWORD);
  });
});

describe('removing a login', () => {
  it('asks once in the dialog, and gives the account its say again', async () => {
    const state = withHost(ROBOT, { login: own() });
    const { user } = await openDialog(ROBOT, { state });
    await user.click(dialog().getByRole('button', { name: 'Remove this login' }));
    expect(dialog().getByText("meshi logs in with the account's SSH settings again.")).toBeInTheDocument();
    expect(dialog().queryByRole('button', { name: /^(Trust|Save)/ })).not.toBeInTheDocument();
    // The way back has the focus, there and back.
    expect(dialog().getByRole('button', { name: 'Keep it' })).toHaveFocus();
    await user.keyboard('{Enter}');
    expect(dialog().getByRole('button', { name: 'Remove this login' })).toHaveFocus();
    await nothingSent(state);

    await user.keyboard('{Enter}');
    await user.click(dialog().getByRole('button', { name: 'Remove' }));
    expect(await screen.findByText('Login removed')).toBeInTheDocument();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(mutations(state)).toEqual([{ method: 'DELETE', path: api(ROBOT, 'login'), body: undefined }]);
    expect(inspection().queryByTestId('host-login')).not.toBeInTheDocument();
    expect(inspection().getByRole('button', { name: 'Set login…' })).toBeInTheDocument();
  });

  it('says so where the account has nothing to log in with either', async () => {
    const { user } = await openDialog(CLOUD, { state: withHost(CLOUD, { login: own(), inspectionConfigured: true }) });
    await dialog().findByText('The account has no SSH key.');
    await user.click(dialog().getByRole('button', { name: 'Remove this login' }));
    expect(dialog().getByText('meshi has nothing to log in with then: the account has no SSH settings.')).toBeInTheDocument();
    await user.click(dialog().getByRole('button', { name: 'Remove' }));
    await screen.findByText('Login removed');
    expect(inspection().getByText(/^The account has no inspection settings/)).toBeInTheDocument();
  });

  it('shows why it is refused, and what the host has now', async () => {
    const state = withHost(ROBOT, { login: own() });
    const { user } = await openDialog(ROBOT, {
      state,
      overrides: [
        http.delete('*/api/v1/hosts/:ns/:name/login', () => {
          hostIn(state, ROBOT).login = own({ user: 'root' });
          return HttpResponse.json({ error: { code: 'conflict', message: 'worker-07 has inspect, asked for by meshi; wait for it' } }, { status: 409 });
        }),
      ],
    });
    await user.click(dialog().getByRole('button', { name: 'Remove this login' }));
    await user.click(dialog().getByRole('button', { name: 'Remove' }));
    expect(await dialog().findByRole('alert')).toHaveTextContent('worker-07 has inspect, asked for by meshi; wait for it');
    // The question is gone, and with it the button that had the focus.
    expect(dialog().getByRole('button', { name: 'Remove this login' })).toHaveFocus();
    await waitFor(() => expect(inspection().getByTestId('host-login')).toHaveTextContent('root, port 2222'));
  });

  it('is not offered where there is no login', async () => {
    await openDialog(ROBOT);
    expect(dialog().queryByRole('button', { name: 'Remove this login' })).not.toBeInTheDocument();
  });
});

describe('where the login shows', () => {
  const buttons = () => screen.queryAllByRole('button', { name: /^(Enter|Set|Change|Remove) login…$/ }).map((b) => b.textContent);

  it('has a row in the panel SSH inspection, also before anybody logged in', async () => {
    const { unmount } = await openHost(ROBOT, { state: withHost(ROBOT, { login: own({ auth: 'Key' }), inspection: null }) });
    expect(inspection().getByTestId('host-login')).toHaveTextContent("this server's own: admin, port 2222, private key");
    expect(inspection().getByText(/^Not inspected yet/)).toBeInTheDocument();
    expect(buttons()).toEqual(['Change login…']);
    unmount();
    await openHost(ROBOT);
    expect(inspection().queryByText('Login')).not.toBeInTheDocument();
  });

  it('names both ways in where meshi has none', async () => {
    await openHost(CLOUD);
    const text = "account has no inspection settings (an SSH key or password). Set a login for this server, or add them in the account's settings.";
    expect(inspection().getByText(`The ${text}`)).toBeInTheDocument();
    expect(screen.getByTestId('disks-reason')).toHaveTextContent(`Nobody has looked at the disks yet: the ${text}`);
  });

  it.each<[string, string, Options]>([
    ['people who may not', CLOUD, { token: VIEWER_TOKEN }],
    ['a server that the account lost', CLOUD, { state: withHost(CLOUD, { phase: 'Missing' }) }],
    ['the archive', ARCHIVED, { state: withHost(ARCHIVED, { inspection: null, inspectionConfigured: false, disks: null }) }],
  ])('sends nobody to a button that is not there: %s', async (_, name, opts) => {
    await openHost(name, opts);
    const text = "account has no inspection settings (an SSH key or password). Add them in the account's settings.";
    expect(inspection().getByText(`The ${text}`)).toBeInTheDocument();
    expect(screen.getByTestId('disks-reason')).toHaveTextContent(`Nobody has looked at the disks yet: the ${text}`);
  });

  it.each<[AcquisitionState, string[]]>([
    ['waiting', ['Enter login…', 'Set login…']],
    ['failed', ['Enter login…', 'Set login…']],
    ['ruledOut', ['Set login…']],
    ['inProgress', ['Set login…']],
    ['acquired', ['Set login…']],
    ['overridden', ['Set login…']],
    ['notRequired', ['Set login…']],
  ])('is entered at the acquisition only while a login may help it: %s', async (state, shown) => {
    await openHost(CLOUD, { state: withHost(CLOUD, { acquisition: { state, message: '', arrival: '' } }) });
    await screen.findByRole('button', { name: 'Set login…' });
    expect(buttons()).toEqual(shown);
  });

  it('is not set of a server that the account lost', async () => {
    await openHost(CLOUD, { state: withHost(CLOUD, { phase: 'Missing', acquisition: { state: 'waiting', message: '', arrival: '' } }) });
    const why = "The account does not list this server any more: its address may be another server's by now";
    for (const [panel, name] of [
      [acquisition(), 'Enter login…'],
      [inspection(), 'Set login…'],
    ] as const) {
      const button = panel.getByRole('button', { name });
      expect(button).toBeDisabled();
      expect(button).toHaveAttribute('title', why);
      expect(panel.getByText(`${why}.`)).toBeInTheDocument();
    }
  });

  it('can only be removed of a server that the account lost', async () => {
    const state = withHost(CLOUD, { phase: 'Missing', login: own() });
    const { user } = await openHost(CLOUD, { state });
    await user.click(await inspection().findByRole('button', { name: 'Remove login…' }));
    expect(buttons()).toEqual(['Remove login…']);
    expect(inspection().getByText(/ not list this server any more: .* So its login can only be removed\.$/)).toBeInTheDocument();
    const question = within(screen.getByRole('dialog', { name: 'Remove the login of edge-1?' }));
    expect(question.getByText(/^The password that is stored for this server goes with it, but not a Secret that somebody made by hand\. A new one /)).toBeInTheDocument();
    await user.click(question.getByRole('button', { name: 'Keep it' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    await nothingSent(state);

    await user.click(inspection().getByRole('button', { name: 'Remove login…' }));
    await user.click(screen.getByRole('button', { name: 'Remove' }));
    expect(await screen.findByText('Login removed')).toBeInTheDocument();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(mutations(state)).toEqual([{ method: 'DELETE', path: api(CLOUD, 'login'), body: undefined }]);
    expect(inspection().queryByTestId('host-login')).not.toBeInTheDocument();
    expect(inspection().getByRole('button', { name: 'Set login…' })).toBeDisabled();
    // Its address may be another server's: nobody asked that one for its key.
    expect(portsRead(state)).toEqual([]);
  });

  it('does not turn into that question while it is open', async () => {
    const { user, state, queryClient } = await openDialog(CLOUD, { state: withHost(CLOUD, { login: own() }) });
    await user.type(passwordField(), PASSWORD);
    hostIn(state, CLOUD).phase = 'Missing';
    await queryClient.invalidateQueries({ queryKey: ['host'] });
    await waitFor(() => expect(inspection().getByText('Remove login…')).toBeInTheDocument());
    expect(passwordField()).toHaveValue(PASSWORD);
    expect(screen.queryByRole('dialog', { name: /^Remove the login/ })).not.toBeInTheDocument();
  });

  it('says why the login of such a server was not removed', async () => {
    const { user } = await openHost(CLOUD, {
      state: withHost(CLOUD, { phase: 'Missing', login: own({ auth: 'Key' }) }),
      overrides: [
        http.delete('*/api/v1/hosts/:ns/:name/login', () =>
          HttpResponse.json({ error: { code: 'conflict', message: 'edge-1 has refresh, asked for by meshi; wait for it' } }, { status: 409 }),
        ),
      ],
    });
    await user.click(await inspection().findByRole('button', { name: 'Remove login…' }));
    const question = within(screen.getByRole('dialog', { name: 'Remove the login of edge-1?' }));
    expect(question.getByText(/^The private key that is stored/)).toBeInTheDocument();
    await user.click(question.getByRole('button', { name: 'Remove' }));
    expect(await question.findByRole('alert')).toHaveTextContent('edge-1 has refresh, asked for by meshi; wait for it');
    expect(inspection().getByTestId('host-login')).toBeInTheDocument();
  });

  it('waits for an operation that is under way', async () => {
    const { user, state, queryClient } = await openHost(ROBOT, { state: withHost(ROBOT, { acquisition: { state: 'failed', message: '', arrival: '' } }) });
    expect(acquisition().getByRole('button', { name: 'Enter login…' })).toBeEnabled();
    await user.click(acquisition().getByRole('button', { name: 'Acquire' }));
    for (const name of ['Enter login…', 'Set login…']) {
      const button = await screen.findByRole('button', { name });
      await waitFor(() => expect(button).toBeDisabled());
      expect(button).toHaveAttribute('title', 'An operation is running on this host');
    }
    takeUpOperation(state, 'default', ROBOT, 'Succeeded');
    await queryClient.invalidateQueries({ queryKey: ['host'] });
    await waitFor(() => expect(inspection().getByRole('button', { name: 'Set login…' })).toBeEnabled());
  });

  it('is not for people who may not change the host, nor for the archive', async () => {
    const waiting = { state: 'waiting', message: '', arrival: '' } as const;
    const { unmount } = await openHost(CLOUD, { state: withHost(CLOUD, { login: own(), acquisition: waiting }), token: VIEWER_TOKEN });
    // They read which login it is.
    expect(inspection().getByTestId('host-login')).toHaveTextContent('admin, port 2222, password');
    expect(buttons()).toEqual([]);
    unmount();
    await openHost(ARCHIVED, { state: withHost(ARCHIVED, { acquisition: waiting }) });
    await screen.findByTestId('archived-banner');
    expect(buttons()).toEqual([]);
  });

  it('stays open while somebody types and the acquisition goes on', async () => {
    const { user, state, queryClient } = await openHost(CLOUD, { state: handedOver() });
    await user.click(acquisition().getByRole('button', { name: 'Enter login…' }));
    await keyIs('new');
    await user.type(passwordField(), 'exam');
    hostIn(state, CLOUD).acquisition = { state: 'overridden', message: '', arrival: '' };
    // Everything is read again but the key: it does not change under the
    // eyes of whoever compares it.
    await queryClient.invalidateQueries();
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Enter login…' })).not.toBeInTheDocument());
    expect(passwordField()).toHaveValue('exam');
    expect(portsRead(state)).toEqual([22]);
  });

  it('is named by the archive dialog, which deletes it', async () => {
    const line = 'Its own login (user, password or key) is deleted, but not a Secret that somebody made by hand; a restored host needs it again.';
    const archive = async (user: UserEvent) => {
      await user.click(within(screen.getByTestId('archive-panel')).getByRole('button', { name: 'Archive…' }));
      return screen.getByRole('dialog', { name: 'Archive worker-07?' });
    };
    const { user, unmount } = await openHost(ROBOT, { state: withHost(ROBOT, { login: own() }) });
    expect(await archive(user)).toHaveTextContent(`You can restore it. ${line}`);
    unmount();
    const other = await openHost(ROBOT);
    expect(await archive(other.user)).not.toHaveTextContent(line);
  });
});
