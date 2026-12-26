// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// meshi asks again for the second factor before somebody lets a person in or
// gives a right: a code of the app, or for people of a provider another
// sign-in there, in a tab of its own. What they were doing goes on, and
// nothing they typed is lost.

import { type APIRequestContext, type Page } from '@playwright/test';
import {
  CSRF,
  FACTOR_HEADER,
  aliceOf,
  auditSince,
  currentSession,
  errorCode,
  expect,
  freshContext,
  givePageSecrets,
  pageHeader,
  providerSignIn,
  signOutFromMenu,
  test,
  uniqueName,
} from './auth';
import { AUTH_URL } from './env';
import { signInAs } from './helpers';
import { codeAt, freshCode, stepAt } from './totp';

test.describe.configure({ mode: 'serial' });

const codeDialog = (page: Page) => page.getByRole('dialog', { name: 'Enter a code from your app' });
const signInDialog = (page: Page) => page.getByRole('dialog', { name: 'Sign in again' });

/** Fills in a new local user on the page and sends it. */
async function createUser(page: Page, name: string) {
  await page.goto('/admin/users');
  await page.getByRole('button', { name: 'New local user' }).click();
  const form = page.getByRole('dialog', { name: 'New local user' });
  await form.getByLabel('User name').fill(name);
  await form.getByLabel('Display name').fill('E2E again');
  await form.getByRole('button', { name: 'Create user' }).click();
  return form;
}

const created = (page: Page, name: string) => page.getByRole('dialog', { name: `User ${name} created` });

/** Makes the person on page, who signed in at a provider, a user-admin, and waits until the page knows. */
async function makeUserAdmin(admin: APIRequestContext, page: Page, binding: string): Promise<void> {
  const user = (await currentSession(page, AUTH_URL))!.principal.replace(/^user:/, '');
  const r = await admin.post('/api/v1/rolebindings', {
    headers: CSRF,
    data: { name: binding, role: 'user-admin', namespaces: ['*'], subjects: [{ kind: 'User', name: user }] },
  });
  expect(r.status(), `bind ${user}`).toBe(201);
  await expect(async () => {
    await page.reload();
    await expect(page.getByRole('link', { name: 'Administration' })).toBeVisible({ timeout: 3_000 });
  }).toPass();
}

test('a session without its code lets nobody in; with a code the person goes on where they were', async ({ browser, adminState, browserName }) => {
  const since = Date.now();
  const alice = aliceOf(browserName);
  // The cookies and the page value of alice's session, as somebody may have
  // copied them: not the ticket.
  const context = await browser.newContext({ baseURL: AUTH_URL, storageState: adminState.storageState });
  await givePageSecrets(context, AUTH_URL, { ...adminState.secrets, ticket: '' });
  const page = await context.newPage();
  const stolen = await context.request.post('/api/v1/users', { headers: CSRF, data: { name: uniqueName('e2e-stolen', browserName) } });
  expect(stolen.status()).toBe(403);
  expect(await errorCode(stolen)).toBe('second_factor_required');

  const name = uniqueName('e2e-again', browserName);
  const form = await createUser(page, name);
  const dialog = codeDialog(page);
  await expect(dialog).toContainText('To create a user, meshi asks again for your second factor');
  await expect(dialog.getByLabel('Code', { exact: true })).toBeFocused();
  await page.screenshot({ path: 'test-results/shots/again-code.png', animations: 'disabled' });

  // A code of long ago.
  await dialog.getByLabel('Code', { exact: true }).fill(codeAt(alice.secret!, stepAt(Date.now()) - 100));
  await dialog.getByRole('button', { name: 'Continue' }).click();
  await expect(dialog).toContainText('The code was not accepted. Type the one that your app shows now.');
  // Not now: nothing was changed, and what was typed is there.
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(form.getByRole('alert')).toContainText('Nothing was changed: this needs a code from your authenticator app, and you gave none.');
  await expect(form.getByLabel('User name')).toHaveValue(name);
  await page.screenshot({ path: 'test-results/shots/again-cancelled.png', animations: 'disabled' });

  await form.getByRole('button', { name: 'Create user' }).click();
  // meshi takes one code a second.
  await page.waitForTimeout(1_100);
  await dialog.getByLabel('Code', { exact: true }).fill(await freshCode(AUTH_URL, alice.secret!));
  await page.keyboard.press('Enter');
  await expect(created(page, name)).toBeVisible();
  await expect(dialog).toHaveCount(0);

  // It is kept nowhere: a page that is read anew asks the tab beside it, also
  // one that was only opened and asked for nothing.
  const kept = await page.evaluate(() => JSON.stringify([{ ...window.sessionStorage }, { ...window.localStorage }, document.cookie, window.location.href]));
  expect(kept).not.toMatch(/factor/i);
  const second = await context.newPage();
  await second.goto('/admin/users');
  await expect(second.getByRole('button', { name: 'New local user' })).toBeVisible();
  const other = `${name}-2`;
  await createUser(page, other);
  await expect(created(page, other)).toBeVisible();
  await expect(codeDialog(page)).toHaveCount(0);
  await page.close();
  await createUser(second, `${name}-3`);
  await expect(codeDialog(second)).toBeVisible();
  await context.close();

  // The audit log says who, in which session, and what for.
  const session = auditSince(since).filter((e) => e.event.startsWith('auth.mfa.') && e.actor.name === `user:${alice.name}` && e.details?.for === 'new-user');
  expect(session.map((e) => `${e.event} ${e.outcome}`)).toEqual(['auth.mfa.failure failure', 'auth.mfa.success success']);
  expect(new Set(session.map((e) => e.actor.session)).size).toBe(1);
  expect(session[0]!.actor.session).toMatch(/^s-/);
});

test('right after a sign-in with a code nobody is asked, and a ticket of another session does not count', async ({ page, adminState, browserName }) => {
  let ticket = '';
  page.on('response', (r) => {
    if (r.url().endsWith('/api/v1/auth/login/mfa')) void r.json().then((b: { factor?: { ticket: string } }) => (ticket = b.factor?.ticket ?? ''));
  });
  await signInAs(page, aliceOf(browserName), '/admin/users');
  const name = uniqueName('e2e-fresh', browserName);
  // Without a page load: the ticket is in this page's memory.
  await page.getByRole('button', { name: 'New local user' }).click();
  const form = page.getByRole('dialog', { name: 'New local user' });
  await form.getByLabel('User name').fill(name);
  await form.getByRole('button', { name: 'Create user' }).click();
  await expect(created(page, name)).toBeVisible();
  await created(page, name).getByRole('button', { name: 'Done' }).click();

  expect(ticket).not.toBe('');
  const ask = async (value: string) =>
    page.request.post('/api/v1/users', { headers: { ...CSRF, ...(await pageHeader(page)), [FACTOR_HEADER]: value }, data: { name } });
  expect(await errorCode(await ask(adminState.secrets.ticket))).toBe('second_factor_required');
  expect(await errorCode(await ask(`${ticket}x`))).toBe('second_factor_required');
  // Its own: there is such a user already.
  expect((await ask(ticket)).status()).toBe(409);
  await signOutFromMenu(page);
});

test('a person of a provider signs in again in another tab, and the first one goes on, but not as somebody else', async ({ adminPage, browser, browserName }) => {
  const context = await freshContext(browser);
  const page = await context.newPage();
  await page.goto('/');
  await providerSignIn(page, 'Keycloak (fake)', 'alice');
  await expect(page.getByTestId('user-menu')).toBeVisible();
  await makeUserAdmin(adminPage.request, page, uniqueName('e2e-keycloak', browserName));

  // The page has the ticket of the sign-in: it fetches it in the first minute.
  const first = uniqueName('e2e-kc', browserName);
  await createUser(page, first);
  await expect(created(page, first)).toBeVisible();

  // As later on: this tab does not get it any more.
  await page.route('**/api/v1/session/factor', (r) =>
    r.fulfill({ status: 403, json: { error: { code: 'second_factor_unavailable', reason: 'sign_in', message: 'Your sign-in is more than a minute ago.' } } }),
  );
  const name = `${first}-2`;
  const form = await createUser(page, name);
  const dialog = signInDialog(page);
  await expect(dialog).toContainText('To create a user, meshi asks again for your second factor, and Keycloak (fake) checks that');
  await page.screenshot({ path: 'test-results/shots/again-provider.png', animations: 'disabled' });
  const before = (await currentSession(page, AUTH_URL))!.name;
  const opened = context.waitForEvent('page');
  await dialog.getByRole('link', { name: 'Sign in with Keycloak (fake)' }).click();
  const tab = await opened;
  await expect(dialog.getByRole('status')).toContainText('Waiting for your sign-in in the other tab');
  await expect(form.getByLabel('User name')).toHaveValue(name);
  await tab.getByRole('button', { name: 'alice', exact: true }).click();
  await expect(tab.getByRole('heading', { name: 'You are signed in again as Alice Example' })).toBeVisible();
  await tab.screenshot({ path: 'test-results/shots/again-signed-in.png', animations: 'disabled' });
  await expect(created(page, name)).toBeVisible();
  await created(page, name).getByRole('button', { name: 'Done' }).click();
  // The first tab goes on in the new session.
  expect((await currentSession(page, AUTH_URL))!.name).not.toBe(before);
  await expect(page.getByRole('row', { name: `User ${name}` })).toBeVisible();
  await expect(page.getByTestId('live-indicator')).toHaveAttribute('data-mode', 'live');

  // Loaded anew, with no other tab open, it asks again. Now somebody else
  // signs in there, and this browser is theirs.
  await tab.close();
  const third = `${first}-3`;
  await createUser(page, third);
  const reopened = context.waitForEvent('page');
  await dialog.getByRole('link', { name: 'Sign in with Keycloak (fake)' }).click();
  const theirs = await reopened;
  await theirs.getByRole('button', { name: 'bob', exact: true }).click();
  await expect(theirs.getByRole('heading', { name: 'You are signed in again as Bob Example' })).toBeVisible();
  await expect(page.getByRole('dialog', { name: 'Somebody else signed in' })).toContainText('Nothing was changed here.');
  await page.screenshot({ path: 'test-results/shots/again-somebody-else.png', animations: 'disabled' });
  const users = await adminPage.request.get('/api/v1/users');
  expect(users.status()).toBe(200);
  expect(await users.text()).not.toContain(third);
  await context.close();
});

test('who signs in with GitHub gives rights as before: it does not tell of a second factor', async ({ adminPage, browser, browserName }) => {
  const context = await freshContext(browser);
  const page = await context.newPage();
  await page.goto('/');
  await providerSignIn(page, 'GitHub (fake)', 'alice');
  await expect(page.getByTestId('user-menu')).toBeVisible();
  await makeUserAdmin(adminPage.request, page, uniqueName('e2e-github', browserName));
  const name = uniqueName('e2e-gh', browserName);
  await createUser(page, name);
  await expect(created(page, name)).toBeVisible();
  await context.close();
});
