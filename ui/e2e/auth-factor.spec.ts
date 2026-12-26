// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What two-factor sign-in needs before it is the default: a lost phone with
// the last recovery code, a new app from the account menu with a recovery
// code, a reset that gives a one-time password, tabs and names of one meshi
// on an http address, and no token field where no shared token is set.

import { type APIRequestContext, type Page } from '@playwright/test';
import {
  CSRF,
  PAGE_HEADER,
  aliceOf,
  auditSince,
  currentSession,
  errorCode,
  expect,
  firstSignIn,
  localForm,
  newAppDialog,
  openUserMenu,
  pageHeader,
  providerSignIn,
  serverOf,
  setUpNewApp,
  signOutFromMenu,
  submitCode,
  submitPassword,
  test,
  uniqueName,
  type LocalUser,
} from './auth';
import { ADMIN_TOKEN, AUTH_PORT, AUTH_URL, IDLE_URL } from './env';
import { signInAs } from './helpers';
import { codeAt, stepAt } from './totp';

test.describe.configure({ mode: 'serial' });

const LOCALHOST_URL = `http://localhost:${AUTH_PORT}`;

/** A local user of their own, after the first sign-in on page, with the recovery codes. */
async function newPerson(admin: APIRequestContext, page: Page, name: string): Promise<{ user: LocalUser; codes: string[] }> {
  const r = await admin.post('/api/v1/users', { headers: CSRF, data: { name, displayName: `E2E ${name}` } });
  expect(r.status(), `create ${name}`).toBe(201);
  const bind = await admin.post('/api/v1/rolebindings', {
    headers: CSRF,
    data: { name: `${name}-viewer`, role: 'viewer', namespaces: ['*'], subjects: [{ kind: 'User', name }] },
  });
  expect(bind.status(), `bind ${name}`).toBe(201);
  const { temporaryPassword } = (await r.json()) as { temporaryPassword: string };
  return firstSignIn(page, { name, password: temporaryPassword, secret: null });
}

/** The password and a recovery code on the sign-in page. */
async function signInWithRecoveryCode(page: Page, user: LocalUser, code: string): Promise<void> {
  await submitPassword(page, user.name, user.password);
  const mfa = page.getByRole('form', { name: 'Two-factor authentication' });
  await mfa.getByRole('button', { name: 'Use a recovery code' }).click();
  await mfa.getByLabel('Recovery code', { exact: true }).fill(code);
  await mfa.getByRole('button', { name: 'Verify' }).click();
  await expect(page.getByTestId('user-menu')).toBeVisible();
}

/** Uses up codes in the account's own dialog: each confirms the person once, for an app that is never set up. */
async function spend(page: Page, user: LocalUser, codes: string[]): Promise<void> {
  for (const code of codes) {
    const r = await page.request.post('/api/v1/session/mfa/totp', {
      headers: { ...CSRF, ...(await pageHeader(page)) },
      data: { password: user.password, code },
    });
    expect(r.status()).toBe(200);
  }
}

test('the phone is lost: the last recovery code is enough for a new app, in the same sign-in', async ({ page, adminPage, browserName }) => {
  const since = Date.now();
  const { user, codes } = await newPerson(adminPage.request, page, uniqueName('e2e-lost', browserName));
  await spend(page, user, codes.slice(1));
  await signOutFromMenu(page);

  await signInWithRecoveryCode(page, user, codes[0]!);
  const dialog = newAppDialog(page);
  await expect(dialog).toContainText('it was the last one');
  // A reload does not lose the offer.
  await page.reload();
  await expect(dialog).toContainText('you cannot sign in again: only an administrator can help then');
  await dialog.getByRole('button', { name: 'Set up a new app' }).click();
  const app = await setUpNewApp(page);
  expect(app.codes).toHaveLength(codes.length);
  await expect(page.getByText('Two-factor authentication is set up')).toBeVisible();
  await page.reload();
  await expect(page.getByTestId('user-menu')).toBeVisible();
  await expect(dialog).toHaveCount(0);
  await signOutFromMenu(page);

  // The old app is over, the new one signs in.
  await submitPassword(page, user.name, user.password);
  const mfa = page.getByRole('form', { name: 'Two-factor authentication' });
  await mfa.getByLabel('Code', { exact: true }).fill(codeAt(user.secret!, stepAt(Date.now()) + 1));
  await mfa.getByRole('button', { name: 'Verify' }).click();
  await expect(localForm(page).getByRole('alert')).toContainText('Sign-in failed.');
  // meshi takes one password a second per user name.
  await page.waitForTimeout(1_100);
  await submitPassword(page, user.name, user.password);
  await submitCode(page, app.secret);
  await expect(page.getByTestId('user-menu')).toBeVisible();
  await expect(dialog).toHaveCount(0);
  await signOutFromMenu(page);

  const events = auditSince(since).filter((e) => e.actor.name === `user:${user.name}` && e.details?.after === 'recovery_code');
  expect(events.map((e) => `${e.event} ${e.outcome}`)).toEqual(['auth.mfa.enrollment.started success', 'auth.mfa.enrolled success']);
});

test('the account menu moves to a new authenticator app with a recovery code', async ({ page, adminPage, browserName }) => {
  const { user, codes } = await newPerson(adminPage.request, page, uniqueName('e2e-move', browserName));
  const menu = await openUserMenu(page);
  await menu.getByRole('menuitem', { name: 'Two-factor authentication' }).click();
  const dialog = page.getByRole('dialog', { name: 'Two-factor authentication' });
  await dialog.getByRole('radio', { name: /^Move to a new authenticator app/ }).check();
  await dialog.getByLabel('Password', { exact: true }).fill(user.password);
  await dialog.getByRole('button', { name: 'Use a recovery code' }).click();
  await dialog.getByLabel('Recovery code', { exact: true }).fill(codes[0]!);
  await dialog.getByRole('button', { name: 'Continue' }).click();
  const app = await setUpNewApp(page);
  await signOutFromMenu(page);
  await signInAs(page, { ...user, secret: app.secret });
  await signOutFromMenu(page);
});

test('a reset of two-factor authentication gives a one-time password; the old one sets up no app', async ({ page, adminPage, browserName }) => {
  const { user } = await newPerson(adminPage.request, page, uniqueName('e2e-reset', browserName));
  await signOutFromMenu(page);

  await adminPage.goto('/admin/users');
  await adminPage.getByRole('button', { name: `Actions for ${user.name}` }).click();
  await adminPage.getByRole('menuitem', { name: 'Reset two-factor…' }).click();
  const ask = adminPage.getByRole('dialog', { name: `Reset two-factor authentication of ${user.name}?` });
  await ask.getByLabel('Reason').fill('e2e: the phone is lost');
  await ask.getByRole('button', { name: 'Reset two-factor' }).click();
  const shown = adminPage.getByRole('dialog', { name: `Password and two-factor authentication of ${user.name} reset` });
  const temporary = ((await shown.getByTestId('temporary-password').textContent()) ?? '').trim();
  expect(temporary).not.toBe('');
  await shown.getByRole('button', { name: 'Done' }).click();

  // The old password leads to the code that nobody has, as any wrong one.
  await submitPassword(page, user.name, user.password);
  await expect(page.getByRole('form', { name: 'Two-factor authentication' })).toBeVisible();
  await page.waitForTimeout(1_100);
  await firstSignIn(page, { name: user.name, password: temporary, secret: null });
  await signOutFromMenu(page);
});

test('on http a new tab gets the sign-in from the one beside it, and the cookie alone opens nothing', async ({ page, context, browserName }) => {
  const alice = aliceOf(browserName);
  await signInAs(page, alice);

  const second = await context.newPage();
  await second.goto('/hosts');
  await expect(second.getByTestId('user-menu')).toBeVisible();
  await expect(second.getByTestId('host-row').first()).toBeVisible();
  expect((await currentSession(second, AUTH_URL))?.principal).toBe(`user:${alice.name}`);

  // What another program of this machine gets: the cookie, and not the value.
  for (const value of ['', 'guessed']) {
    const r = await context.request.get('/api/v1/hosts', { headers: value ? { [PAGE_HEADER]: value } : {} });
    expect(r.status()).toBe(401);
    expect(await errorCode(r)).toBe('page_value_required');
  }
  const stream = await context.request.get('/api/v1/events');
  expect(stream.status()).toBe(401);

  // No tab is left that knows it: the next one signs in.
  await page.close();
  await second.close();
  const third = await context.newPage();
  await third.goto('/');
  await expect(third.getByRole('heading', { name: 'Sign in to meshi' })).toBeVisible();
  await expect(third.getByRole('status')).toContainText('On an http address a sign-in belongs to the tab it was made in.');
  await signInAs(third, alice);

  // A tab that signs in again takes the others with it.
  const fourth = await context.newPage();
  await fourth.goto('/hosts');
  await expect(fourth.getByTestId('user-menu')).toBeVisible();
  await signOutFromMenu(third);
  await expect(fourth.getByRole('heading', { name: 'Sign in to meshi' })).toBeVisible();
});

test('localhost and 127.0.0.1 are one place for local users; a provider goes to the address of publicURL', async ({ page, browserName }) => {
  const alice = aliceOf(browserName);
  await page.goto(`${LOCALHOST_URL}/`);
  await expect(localForm(page)).toBeVisible();
  await expect(page.getByRole('list', { name: 'Identity providers' })).toHaveCount(0);
  await submitPassword(page, alice.name, alice.password);
  await submitCode(page, alice.secret!);
  await expect(page.getByTestId('user-menu')).toBeVisible();
  expect(serverOf(page)).toBe(LOCALHOST_URL);
  expect((await currentSession(page, LOCALHOST_URL))?.principal).toBe(`user:${alice.name}`);
  await page.reload();
  await expect(page.getByTestId('user-menu')).toBeVisible();

  // The browser keeps the cookies of the two names apart: a sign-in at each.
  await page.goto(`${AUTH_URL}/`);
  await expect(page.getByRole('heading', { name: 'Sign in to meshi' })).toBeVisible();
  await page.goto(`${LOCALHOST_URL}/`);
  await expect(page.getByTestId('user-menu')).toBeVisible();
  // Signing out is a write, with this name as its Origin.
  await signOutFromMenu(page);

  // A shared token becomes no session here: its cookie alone would open
  // meshi. It stays with the tab.
  await page.getByRole('button', { name: 'Use an API token' }).click();
  const token = page.getByRole('form', { name: 'Sign in with an API token' });
  await token.getByRole('textbox', { name: 'API token' }).fill(ADMIN_TOKEN);
  await token.getByRole('button', { name: 'Sign in', exact: true }).click();
  await expect(page.getByTestId('role-badge')).toHaveText('admin');
  await page.reload();
  await expect(page.getByTestId('role-badge')).toHaveText('admin');
  expect((await page.context().cookies(LOCALHOST_URL)).map((c) => c.name)).not.toContain('meshi-session');
  // There is no session, and so no menu of a person.
  await page.getByRole('button', { name: 'Sign out' }).click();
  await expect(page.getByRole('heading', { name: 'Sign in to meshi' })).toBeVisible();

  // The provider knows one address of meshi: the page links there.
  await page.goto(`${LOCALHOST_URL}/`);
  await page.getByRole('link', { name: AUTH_URL, exact: true }).click();
  await page.waitForURL(`${AUTH_URL}/`);
  await providerSignIn(page, 'GitHub (fake)', 'alice');
  expect(serverOf(page)).toBe(AUTH_URL);
  expect((await currentSession(page, AUTH_URL))?.principal).toMatch(/^user:github-alice/);
});

test('the sign-in page has no token field where no shared token is set', async ({ page }) => {
  await page.goto(`${IDLE_URL}/`);
  await expect(localForm(page)).toBeVisible();
  await expect(page.getByRole('button', { name: 'Use an API token' })).toHaveCount(0);
  await expect(page.getByLabel('API token')).toHaveCount(0);
  await page.goto(`${AUTH_URL}/`);
  await expect(page.getByRole('button', { name: 'Use an API token' })).toBeVisible();
});
