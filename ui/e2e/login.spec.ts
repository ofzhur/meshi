// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, test, type APIRequestContext, type Locator, type Page } from '@playwright/test';
import { ADMIN_TOKEN, EXISTING_ACCOUNT, OLD_GIT, OLD_WEB } from './env';
import { openHost, signIn } from './helpers';

// Operations run against the dev server's SSH servers in the background.
const OPERATION_TIMEOUT = 45_000;

const WRONG_PASSWORD = 'Wrong-lantern-2026';
// The host key of no server.
const OTHER_KEY = `SHA256:${'A'.repeat(43)}`;

type Existing = typeof OLD_WEB | typeof OLD_GIT;

/** What these tests read of a host in the API. */
interface HostAnswer {
  acquisition: { state: string; message: string; arrival: string };
  login: { auth: string; user: string; port: number; hostKey: string } | null;
  lastOperation: { id: string; action: string; state: string } | null;
  detailsUpdated: string | null;
  disks: unknown;
}

const headers = { Authorization: `Bearer ${ADMIN_TOKEN}` };
const hostAPI = (h: Existing) => `/api/v1/hosts/${h.namespace}/${h.name}`;

/** The host in the API; null while it is not there. */
async function hostNow(request: APIRequestContext, h: Existing): Promise<HostAnswer | null> {
  const r = await request.get(hostAPI(h), { headers });
  if (r.status() === 404) return null;
  expect(r.ok()).toBe(true);
  return (await r.json()) as HostAnswer;
}

/** Waits for the state of a host's acquisition, with no operation under way: "waiting", "failed" or "acquired". */
async function acquisitionIs(request: APIRequestContext, h: Existing, state: string) {
  await expect
    .poll(
      async () => {
        const host = await hostNow(request, h);
        const op = host?.lastOperation?.state;
        return !host || !host.detailsUpdated || op === 'Pending' || op === 'Running' ? 'busy' : host.acquisition.state;
      },
      { timeout: OPERATION_TIMEOUT },
    )
    .toBe(state);
}

/**
 * Has a host's server just come: without a login, waiting to be acquired,
 * and with nothing known of it. A host that is deleted comes back like that
 * with its account's next sync. As the dev server starts its server was
 * there before, and meshi would only look at it (takeover.spec.ts).
 */
async function putBack(request: APIRequestContext, h: Existing) {
  const untouched = await hostNow(request, h);
  if (untouched?.acquisition.state === 'waiting' && !untouched.acquisition.arrival && !untouched.login) return;
  // meshi refuses it while an operation runs, which may be one of its own.
  const gone = async (path: string) =>
    expect.poll(async () => (await request.delete(path, { headers })).status(), { timeout: OPERATION_TIMEOUT }).not.toBe(409);
  await gone(`${hostAPI(h)}/login`);
  await gone(hostAPI(h));
  expect((await request.post(`/api/v1/accounts/${h.namespace}/${EXISTING_ACCOUNT}/sync`, { headers })).ok()).toBe(true);
  await acquisitionIs(request, h, 'waiting');
  const back = await hostNow(request, h);
  expect(back?.login).toBeNull();
  expect(back?.disks).toBeNull();
}

/** The host key that a server shows on a port. */
async function keyOf(request: APIRequestContext, h: Existing, port: number): Promise<string> {
  const r = await request.post(`${hostAPI(h)}/login/host-key`, { headers, data: { port } });
  const { hostKey } = (await r.json()) as { hostKey: string };
  expect(hostKey).toMatch(/^SHA256:/);
  return hostKey;
}

/** Gives a host a login in the API and has meshi log in with it; waits until the acquisition is where it ends. */
async function logIn(request: APIRequestContext, h: Existing, hostKey: string, ends: string) {
  const data = { auth: 'Password', user: h.user, port: h.port, password: h.password, hostKey };
  expect((await request.put(`${hostAPI(h)}/login`, { headers, data })).ok()).toBe(true);
  // 409 where meshi was faster: it logs in to a host that waits on its own.
  const asked = await request.post(`${hostAPI(h)}/actions`, { headers, data: { action: 'acquire' } });
  expect([202, 409]).toContain(asked.status());
  await acquisitionIs(request, h, ends);
}

const inspection = (page: Page) => page.getByTestId('inspection-panel');
const acquisition = (page: Page) => page.getByTestId('acquisition-panel');
const dialogOf = (page: Page, h: Existing) => page.getByRole('dialog', { name: `Login for ${h.title}` });
const serverKey = (dialog: Locator) => dialog.getByTestId('server-key');
const passwordField = (dialog: Locator) => dialog.getByRole('textbox', { name: 'Password', exact: true });

/** Opens the dialog with a button of the host's page, and waits for the server's key. */
async function openLogin(page: Page, h: Existing, button: 'Enter login…' | 'Set login…' | 'Change login…', state: string): Promise<Locator> {
  await page.getByRole('button', { name: button }).click();
  const dialog = dialogOf(page, h);
  await expect(serverKey(dialog)).toHaveAttribute('data-state', state);
  return dialog;
}

/** The logins that the page sends from now on: the password and the host key each goes to. */
function sentLogins(page: Page): { password?: string; hostKey?: string }[] {
  const sent: { password?: string; hostKey?: string }[] = [];
  page.on('request', (r) => {
    if (r.method() === 'PUT' && r.url().endsWith('/login')) sent.push(r.postDataJSON() as { password?: string; hostKey?: string });
  });
  return sent;
}

/** That a secret is neither on the page nor in what the API says of the host. */
async function nowhere(page: Page, request: APIRequestContext, h: Existing, secret: string) {
  expect(await page.content()).not.toContain(secret);
  for (const path of ['', '/disks']) {
    expect(await (await request.get(hostAPI(h) + path, { headers })).text()).not.toContain(secret);
  }
}

test.beforeAll(async ({ request }) => {
  await putBack(request, OLD_WEB);
  await putBack(request, OLD_GIT);
});

test.beforeEach(async ({ page }) => {
  await signIn(page);
});

test.afterEach(async ({ request }) => {
  await putBack(request, OLD_WEB);
  await putBack(request, OLD_GIT);
});

test('a server with a password of its own is acquired once somebody saw its key and entered it', async ({ page, request }) => {
  const key = await keyOf(request, OLD_WEB, OLD_WEB.port);
  await openHost(page, OLD_WEB);
  await expect(page.getByTestId('phase-badge')).toHaveText('Pending');
  await expect(page.getByTestId('phase-words')).toHaveText('waiting for acquisition');
  await expect(inspection(page).getByTestId('host-login')).toHaveCount(0);
  await expect(inspection(page).getByRole('button', { name: 'Set login…' })).toBeEnabled();

  const sent = sentLogins(page);
  const dialog = await openLogin(page, OLD_WEB, 'Enter login…', 'new');
  await expect(dialog).toContainText(`${EXISTING_ACCOUNT}, server 2345701`);
  await expect(serverKey(dialog)).toContainText(key);
  await expect(serverKey(dialog)).toContainText('Nobody has confirmed this key yet.');
  await expect(dialog.getByLabel('User')).toHaveValue('root');
  await expect(dialog.getByLabel('Port')).toHaveValue('22');
  await passwordField(dialog).fill(OLD_WEB.password);
  await dialog.getByRole('button', { name: 'Trust this key and log in' }).click();
  await expect(dialog).toBeHidden();

  await expect(inspection(page).getByTestId('host-login')).toHaveText("this server's own: root, port 22, password");
  await expect(acquisition(page).getByTestId('acquisition-state')).toHaveText('acquired', { timeout: OPERATION_TIMEOUT });
  await expect(page.getByRole('button', { name: 'Enter login…' })).toHaveCount(0);
  await expect(inspection(page).getByRole('button', { name: 'Change login…' })).toBeEnabled();
  expect(sent.map((l) => l.hostKey)).toEqual([key]);

  // Kept by meshi, not only on the page.
  await page.reload();
  await expect(inspection(page).getByTestId('host-login')).toHaveText("this server's own: root, port 22, password");
  await nowhere(page, request, OLD_WEB, OLD_WEB.password);
});

test('a wrong password says so on the page, and the login is changed', async ({ page, request }) => {
  await openHost(page, OLD_WEB);
  const first = await openLogin(page, OLD_WEB, 'Enter login…', 'new');
  await passwordField(first).fill(WRONG_PASSWORD);
  await first.getByRole('button', { name: 'Trust this key and log in' }).click();
  await expect(first).toBeHidden();
  await expect(acquisition(page).getByTestId('acquisition-state')).toHaveText('acquisition failed', { timeout: OPERATION_TIMEOUT });
  await expect(acquisition(page)).toContainText('logging in as root: the server refused the password');
  await acquisitionIs(request, OLD_WEB, 'failed');
  await nowhere(page, request, OLD_WEB, WRONG_PASSWORD);

  // The key is the one that was confirmed; the password has to be typed again.
  const again = await openLogin(page, OLD_WEB, 'Change login…', 'known');
  await expect(passwordField(again)).toHaveValue('');
  await passwordField(again).fill(OLD_WEB.password);
  await again.getByRole('button', { name: 'Save and log in' }).click();
  await expect(again).toBeHidden();
  await expect(acquisition(page).getByTestId('acquisition-state')).toHaveText('acquired', { timeout: OPERATION_TIMEOUT });
  await expect(acquisition(page)).not.toContainText('the server refused the password');
  await nowhere(page, request, OLD_WEB, OLD_WEB.password);
});

test('a press straight from the port shows the key of that port first, and sends nothing', async ({ page, request }) => {
  const gitKey = await keyOf(request, OLD_GIT, OLD_GIT.gitPort);
  const key = await keyOf(request, OLD_GIT, OLD_GIT.port);
  expect(gitKey).not.toBe(key);
  await openHost(page, OLD_GIT);
  const sent = sentLogins(page);
  const dialog = await openLogin(page, OLD_GIT, 'Enter login…', 'new');
  await expect(serverKey(dialog)).toContainText(gitKey);
  await dialog.getByLabel('User').fill(OLD_GIT.user);
  await passwordField(dialog).fill(OLD_GIT.password);
  const save = dialog.getByRole('button', { name: 'Trust this key and log in' });

  // Leaving the field reads the key of the other port, and that key comes
  // while the button is held down: a press that began before it is no
  // consent to it.
  await dialog.getByLabel('Port').fill(String(OLD_GIT.port));
  await save.hover();
  await page.mouse.down();
  await expect(serverKey(dialog)).toContainText(key);
  await page.mouse.up();
  await expect(save).toBeEnabled();
  await expect(serverKey(dialog)).toHaveAttribute('data-state', 'new');
  expect(sent).toEqual([]);

  // The same with a press as fast as they come, back to the first port and
  // there again: it saves nothing either.
  for (const [port, shown] of [
    [OLD_GIT.gitPort, gitKey],
    [OLD_GIT.port, key],
  ] as const) {
    await dialog.getByLabel('Port').fill(String(port));
    await save.click();
    await expect(serverKey(dialog)).toContainText(shown);
    await expect(save).toBeEnabled();
    expect(sent).toEqual([]);
  }

  // The next press agrees to the key that is there.
  await save.click();
  await expect(dialog).toBeHidden();
  expect(sent).toEqual([{ auth: 'Password', user: OLD_GIT.user, port: OLD_GIT.port, password: OLD_GIT.password, hostKey: key }]);
  await expect(inspection(page).getByTestId('host-login')).toHaveText("this server's own: admin, port 2222, password");
  await expect(acquisition(page).getByTestId('acquisition-state')).toHaveText('acquired', { timeout: OPERATION_TIMEOUT });
});

test('another key than the known one needs a tick', async ({ page, request }) => {
  // Somebody confirmed a key that the server does not have: to meshi it is
  // a server that was reinstalled, or another one in between.
  await logIn(request, OLD_GIT, OTHER_KEY, 'failed');
  const key = await keyOf(request, OLD_GIT, OLD_GIT.port);
  await openHost(page, OLD_GIT);
  await expect(acquisition(page)).toContainText('host key');
  const sent = sentLogins(page);
  const dialog = await openLogin(page, OLD_GIT, 'Change login…', 'changed');
  await expect(serverKey(dialog)).toContainText(key);
  await expect(serverKey(dialog)).toContainText(`The server shows another key than meshi knows (${OTHER_KEY}).`);
  await passwordField(dialog).fill(OLD_GIT.password);
  const save = dialog.getByRole('button', { name: 'Trust this key and log in' });
  await expect(save).toBeDisabled();
  await passwordField(dialog).press('Enter');

  await dialog.getByLabel('The server was reinstalled or replaced: trust this key').check();
  await expect(save).toBeEnabled();
  expect(sent).toEqual([]);
  await save.click();
  await expect(dialog).toBeHidden();
  expect(sent.map((l) => l.hostKey)).toEqual([key]);
  await expect(acquisition(page).getByTestId('acquisition-state')).toHaveText('acquired', { timeout: OPERATION_TIMEOUT });
});

test('the login of an acquired host is changed and removed', async ({ page, request }) => {
  await logIn(request, OLD_WEB, await keyOf(request, OLD_WEB, OLD_WEB.port), 'acquired');
  await openHost(page, OLD_WEB);

  // An acquired host is inspected with the new login.
  const change = await openLogin(page, OLD_WEB, 'Change login…', 'known');
  await passwordField(change).fill(OLD_WEB.password);
  await change.getByRole('button', { name: 'Save and log in' }).click();
  await expect(change).toBeHidden();
  await expect
    .poll(async () => (await hostNow(request, OLD_WEB))?.lastOperation, { timeout: OPERATION_TIMEOUT })
    .toMatchObject({ action: 'inspect', state: 'Succeeded' });

  const dialog = await openLogin(page, OLD_WEB, 'Change login…', 'known');
  await dialog.getByRole('button', { name: 'Remove this login' }).click();
  await expect(dialog).toContainText('meshi has nothing to log in with then: the account has no SSH settings.');
  await dialog.getByRole('button', { name: 'Keep it' }).click();
  await expect(dialog.getByRole('button', { name: 'Save and log in' })).toBeVisible();
  await dialog.getByRole('button', { name: 'Remove this login' }).click();
  await dialog.getByRole('button', { name: 'Remove', exact: true }).click();
  await expect(page.getByText('Login removed', { exact: true })).toBeVisible();
  await expect(dialog).toBeHidden();
  await expect(inspection(page).getByTestId('host-login')).toHaveCount(0);
  await expect(inspection(page).getByRole('button', { name: 'Set login…' })).toBeEnabled();
  expect((await hostNow(request, OLD_WEB))?.login).toBeNull();
});

test('on a low screen every control of the dialog can be reached, and Enter shows a new key first', async ({ page, request }) => {
  await page.setViewportSize({ width: 1280, height: 480 });
  // The highest dialog: a key that changed, on a host that has a login.
  await logIn(request, OLD_GIT, OTHER_KEY, 'failed');
  await openHost(page, OLD_GIT);
  const changed = await openLogin(page, OLD_GIT, 'Change login…', 'changed');
  await changed.hover({ position: { x: 5, y: 5 } });
  for (const control of [
    changed.getByLabel('User'),
    changed.getByLabel('Port'),
    changed.getByRole('radio', { name: 'Password' }),
    passwordField(changed),
    changed.getByRole('button', { name: 'Copy host key fingerprint' }),
    changed.getByLabel('The server was reinstalled or replaced: trust this key'),
    changed.getByRole('button', { name: 'Remove this login' }),
    changed.getByRole('button', { name: 'Cancel' }),
    changed.getByRole('button', { name: 'Trust this key and log in' }),
  ]) {
    // With the wheel, as a person gets there: a script could scroll what
    // nobody can.
    await expect
      .poll(async () => {
        const box = await control.boundingBox();
        if (box && box.y >= 0 && box.y + box.height <= 480) return true;
        await page.mouse.wheel(0, box && box.y < 0 ? -40 : 40);
        return false;
      })
      .toBe(true);
    // Nothing lies over it.
    expect(
      await control.evaluate((el) => {
        const { left, top, width, height } = el.getBoundingClientRect();
        const at = document.elementFromPoint(left + width / 2, top + height / 2);
        return at !== null && (el.contains(at) || at.contains(el));
      }),
    ).toBe(true);
  }
  await changed.getByRole('button', { name: 'Cancel' }).click();
  await expect(changed).toBeHidden();

  // Lower still, the key of a new server is below the screen while the
  // password has the focus.
  await page.setViewportSize({ width: 1280, height: 360 });
  const key = await keyOf(request, OLD_WEB, OLD_WEB.port);
  await openHost(page, OLD_WEB);
  const sent = sentLogins(page);
  const dialog = await openLogin(page, OLD_WEB, 'Enter login…', 'new');
  await expect(serverKey(dialog)).not.toBeInViewport({ ratio: 1 });
  await passwordField(dialog).fill(OLD_WEB.password);
  await passwordField(dialog).press('Enter');
  await expect(serverKey(dialog).getByText(key)).toBeInViewport({ ratio: 1 });
  expect(sent).toEqual([]);
  await passwordField(dialog).press('Enter');
  await expect(dialog).toBeHidden();
  expect(sent.map((l) => l.hostKey)).toEqual([key]);
});

test('a refusal is about the fields that the dialog has, and shows at them', async ({ page, request }) => {
  const hostKey = await keyOf(request, OLD_WEB, OLD_WEB.port);
  const good = { auth: 'Password', user: 'root', port: 22, password: OLD_WEB.password, hostKey };
  for (const [change, field] of [
    [{ auth: 'Other' }, 'auth'],
    [{ user: 'two words' }, 'user'],
    [{ port: 70000 }, 'port'],
    [{ password: '' }, 'password'],
    [{ auth: 'Key', password: undefined }, 'sshPrivateKey'],
    [{ hostKey: '' }, 'hostKey'],
  ] as const) {
    const refused = await request.put(`${hostAPI(OLD_WEB)}/login`, { headers, data: { ...good, ...change } });
    expect(refused.status()).toBe(422);
    const { error } = (await refused.json()) as { error: { message: string } };
    expect(error.message).toMatch(new RegExp(`^${field}: `));
    expect(error.message).not.toContain(OLD_WEB.password);
  }
  const read = await request.post(`${hostAPI(OLD_WEB)}/login/host-key`, { headers, data: { port: 70000 } });
  expect(read.status()).toBe(422);
  expect(await read.text()).toContain('port: ');

  // Only the API finds that this is no key.
  const noKey = 'bm90LWEta2V5';
  await openHost(page, OLD_WEB);
  const dialog = await openLogin(page, OLD_WEB, 'Set login…', 'new');
  await dialog.getByRole('radio', { name: 'Private key' }).check();
  const field = dialog.getByRole('textbox', { name: 'Private key' });
  await field.fill(`-----BEGIN OPENSSH PRIVATE KEY-----\n${noKey}\n-----END OPENSSH PRIVATE KEY-----`);
  await dialog.getByRole('button', { name: 'Trust this key and log in' }).click();
  await expect(field).toHaveAccessibleDescription(/is not an SSH private key meshi can read/);
  await expect(field).toBeFocused();
  await expect(dialog.getByRole('alert')).toHaveText(/^is not an SSH private key meshi can read/);
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  expect((await hostNow(request, OLD_WEB))?.login).toBeNull();
  await nowhere(page, request, OLD_WEB, noKey);
});
