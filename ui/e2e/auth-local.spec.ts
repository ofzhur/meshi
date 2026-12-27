// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Local users: password and TOTP, the first sign-in with a temporary
// password (TOTP enrolment, recovery codes, a new password), a recovery
// code, a password change, the lockout, an expired sign-in step, and the
// bootstrap user. Each browser project signs in as its own users.

import { type APIRequestContext } from '@playwright/test';
import {
  CSRF,
  PAGE_HEADER,
  aliceOf,
  apiSignIn,
  currentSession,
  declineNewApp,
  errorCode,
  expect,
  firstSignIn,
  localForm,
  lockedOf,
  newPassword,
  newUserOf,
  openUserMenu,
  serverOf,
  signOutFromMenu,
  submitCode,
  submitPassword,
  test,
  type LocalUser,
} from './auth';
import { AUTH_URL, BOOTSTRAP_USER, bootstrapPassword } from './env';
import { signInAs } from './helpers';
import { freshCode } from './totp';

test.describe.configure({ mode: 'serial' });

const GENERIC_CODE_FAILURE = /^Sign-in failed\. Check your user name, password and code\. After \d+ failed attempts an account is locked for /;
const STEP_EXPIRED = 'The sign-in took too long, was started in another tab, or the account was changed meanwhile. Sign in again.';

// meshi takes one password a second per user name (429 too_many_failures).
const NAME_INTERVAL_MS = 1_100;

/** POST /api/v1/auth/login/password, again after the per-name throttle's Retry-After. */
async function postPassword(request: APIRequestContext, username: string, password: string) {
  for (;;) {
    const r = await request.post('/api/v1/auth/login/password', { headers: CSRF, data: { username, password } });
    if (r.status() !== 429) return r;
    const wait = Number(r.headers()['retry-after'] ?? '1');
    await new Promise((resolve) => setTimeout(resolve, Math.max(1, wait) * 1000 + 100));
  }
}

interface UserState {
  state: string;
  mfa: boolean;
  recoveryCodesLeft: number;
}

async function userState(admin: APIRequestContext, name: string): Promise<UserState> {
  const r = await admin.get(`/api/v1/users/${name}`);
  expect(r.status()).toBe(200);
  return (await r.json()) as UserState;
}

test('alice signs in with her password and a TOTP code', async ({ page, browserName, baseURL }) => {
  const alice = aliceOf(browserName);
  await signInAs(page, alice);
  await expect(page.getByTestId('role-badge')).toHaveText('admin');
  expect((await currentSession(page, baseURL!))?.principal).toBe(`user:${alice.name}`);
  const menu = await openUserMenu(page);
  await expect(menu).toContainText('Local user');
  await expect(menu.getByRole('menuitem', { name: 'Change password' })).toBeVisible();
  await expect(menu.getByRole('menuitem', { name: 'Two-factor authentication' })).toBeVisible();
  await menu.getByRole('menuitem', { name: 'Your sessions' }).click();
  const sessions = page.getByRole('dialog', { name: 'Your sessions' });
  await expect(sessions.getByTestId('own-session').filter({ hasText: 'This session' })).toHaveCount(1);
  await page.keyboard.press('Escape');
  await expect(sessions).toBeHidden();
  await signOutFromMenu(page);
  expect(await currentSession(page, baseURL!)).toBeNull();
});

// The user of the first sign-in, for the tests after it.
let enrolled: { user: LocalUser; codes: string[] } | null = null;

test('the first sign-in enrols TOTP, shows the recovery codes and changes the temporary password', async ({ page, adminPage, browserName }) => {
  let user = newUserOf(browserName);
  // A retry finds the user signed in once already: a reset gives it a
  // temporary password again and removes its TOTP.
  const before = await userState(adminPage.request, user.name);
  if (before.state !== 'PendingPasswordChange' || before.mfa) {
    const r = await adminPage.request.post(`/api/v1/users/${user.name}/password-reset`, {
      headers: CSRF,
      data: { reason: 'e2e: first sign-in again', resetMFA: true },
    });
    expect(r.status()).toBe(200);
    user = { ...user, password: ((await r.json()) as { temporaryPassword: string }).temporaryPassword };
  }

  enrolled = await firstSignIn(page, user);
  await expect(page.getByTestId('role-badge')).toHaveText('viewer');
  await expect(page.getByTestId('read-only-badge')).toBeVisible();
  await signOutFromMenu(page);

  const after = await userState(adminPage.request, user.name);
  expect(after.state).toBe('Active');
  expect(after.mfa).toBe(true);
  expect(after.recoveryCodesLeft).toBe(enrolled.codes.length);
});

test('a recovery code signs in once; the password changes from the user menu', async ({ page }) => {
  test.skip(!enrolled, 'needs the first sign-in');
  const { user, codes } = enrolled!;

  // The recovery code in place of the app's code.
  await page.goto('/');
  await submitPassword(page, user.name, user.password);
  const mfa = page.getByRole('form', { name: 'Two-factor authentication' });
  await mfa.getByRole('button', { name: 'Use a recovery code' }).click();
  await mfa.getByLabel('Recovery code', { exact: true }).fill(codes[0]!);
  await mfa.getByRole('button', { name: 'Verify' }).click();
  await expect(page.getByTestId('user-menu')).toBeVisible();
  await declineNewApp(page, `${codes.length - 1} codes are left.`);

  // A new password: the current one and a code of the app.
  const menu = await openUserMenu(page);
  await menu.getByRole('menuitem', { name: 'Change password' }).click();
  const dialog = page.getByRole('dialog', { name: 'Change password' });
  const password = newPassword();
  await dialog.getByLabel('Current password', { exact: true }).fill(user.password);
  await dialog.getByLabel('New password', { exact: true }).fill(password);
  await dialog.getByLabel('Repeat the password', { exact: true }).fill(password);
  await dialog.getByLabel('Code', { exact: true }).fill(await freshCode(serverOf(page), user.secret!));
  await dialog.getByRole('button', { name: 'Change password' }).click();
  await expect(page.getByText('Password changed')).toBeVisible();
  await expect(dialog).toHaveCount(0);
  enrolled = { user: { ...user, password }, codes };
  await signOutFromMenu(page);

  // The new password with the next recovery code.
  await submitPassword(page, user.name, password);
  await mfa.getByRole('button', { name: 'Use a recovery code' }).click();
  await mfa.getByLabel('Recovery code', { exact: true }).fill(codes[1]!);
  await mfa.getByRole('button', { name: 'Verify' }).click();
  await expect(page.getByTestId('user-menu')).toBeVisible();
  await declineNewApp(page, `${codes.length - 2} codes are left.`);
  await signOutFromMenu(page);

  // A used recovery code is refused, with the answer of any failure.
  await submitPassword(page, user.name, password);
  await mfa.getByRole('button', { name: 'Use a recovery code' }).click();
  await mfa.getByLabel('Recovery code', { exact: true }).fill(codes[0]!);
  await mfa.getByRole('button', { name: 'Verify' }).click();
  await expect(localForm(page).getByRole('alert')).toHaveText(GENERIC_CODE_FAILURE);
  await expect(page.getByTestId('user-menu')).toHaveCount(0);
});

test('failed sign-ins lock the user; an administrator unlocks it', async ({ page, adminPage, browserName, baseURL }) => {
  const locked = lockedOf(browserName);
  // Ten failures through the API, as the page sends them: a wrong
  // password still leads to the code step, and the code step fails.
  for (let i = 0; i < 10; i++) {
    const pw = await postPassword(page.request, locked.name, `${locked.password}-wrong`);
    expect(pw.status()).toBe(200);
    expect(((await pw.json()) as { next: string }).next).toBe('mfa');
    const code = await page.request.post('/api/v1/auth/login/mfa', {
      headers: { ...CSRF, [PAGE_HEADER]: pw.headers()[PAGE_HEADER.toLowerCase()] ?? '' },
      data: { code: '000000' },
    });
    expect(code.status()).toBe(401);
  }

  // The right password and code are refused now, with the same answer.
  await page.goto('/');
  await page.waitForTimeout(NAME_INTERVAL_MS);
  await submitPassword(page, locked.name, locked.password);
  await submitCode(page, locked.secret!);
  await expect(localForm(page).getByRole('alert')).toHaveText(GENERIC_CODE_FAILURE);
  await expect(page.getByTestId('user-menu')).toHaveCount(0);

  // The administrator sees the lockout and ends it.
  await adminPage.goto('/admin/users');
  const row = adminPage.getByRole('row', { name: `User ${locked.name}`, exact: true });
  await expect(row.getByTestId('user-state')).toHaveText('Locked');
  await row.getByRole('button', { name: `Actions for ${locked.name}` }).click();
  await adminPage.getByRole('menuitem', { name: 'Unlock…' }).click();
  const dialog = adminPage.getByRole('dialog', { name: `Unlock ${locked.name}?` });
  await dialog.getByLabel('Reason').fill('e2e: unlock after the lockout test');
  await dialog.getByRole('button', { name: 'Unlock', exact: true }).click();
  await expect(row.getByTestId('user-state')).toHaveText('Active');

  // And the user signs in.
  await apiSignIn(page.context(), baseURL!, locked);
  expect((await currentSession(page, baseURL!))?.principal).toBe(`user:${locked.name}`);
});

test('two passwords for one user name within a second: the page says to wait', async ({ page, browserName }) => {
  const name = `nobody-${browserName}`;
  await page.goto('/');
  const form = localForm(page);
  await form.getByLabel('User name').fill(name);
  await form.getByLabel('Password', { exact: true }).fill('Not-the-password-2026');
  // One attempt for the name, then the page's own within the second.
  const first = await postPassword(page.request, name, 'Not-the-password-2026');
  expect(first.status()).toBe(200);
  await form.getByRole('button', { name: 'Sign in', exact: true }).click();
  await expect(form.getByRole('alert')).toHaveText(/^Too many failed sign-ins\. Try again in \d+ seconds?\.$/);
});

test('a code sent after the sign-in step expired answers 401 invalid_session', async ({ page, context, browserName }) => {
  const alice = aliceOf(browserName);
  await page.goto('/');
  await submitPassword(page, alice.name, alice.password);
  await expect(page.getByRole('form', { name: 'Two-factor authentication' })).toBeVisible();

  // The step cookie lives 10 minutes; the browser drops it then.
  expect((await context.cookies()).some((c) => c.name === 'meshi-step')).toBe(true);
  await context.clearCookies({ name: 'meshi-step' });

  const api = await page.request.post('/api/v1/auth/login/mfa', { headers: CSRF, data: { code: '000000' } });
  expect(api.status()).toBe(401);
  expect(await errorCode(api)).toBe('invalid_session');

  // The page starts the sign-in again.
  const form = page.getByRole('form', { name: 'Two-factor authentication' });
  await form.getByLabel('Code', { exact: true }).fill('000000');
  await form.getByRole('button', { name: 'Verify' }).click();
  await expect(localForm(page).getByRole('alert')).toHaveText(STEP_EXPIRED);
  await expect(localForm(page).getByLabel('User name')).toHaveValue(alice.name);
});

test('the bootstrap user signs in once with the one-time password', async ({ page, adminPage }, testInfo) => {
  test.skip(testInfo.project.metadata.bootstrap !== true, 'the first browser project signs in as the bootstrap user');
  const password = bootstrapPassword();
  test.skip(password === '', 'MESHI_E2E_BOOTSTRAP_PASSWORD is not set (the banner of the dev server holds it)');
  const before = await userState(adminPage.request, BOOTSTRAP_USER);
  test.skip(before.state !== 'PendingPasswordChange', 'an earlier attempt used the one-time password');

  const { user } = await firstSignIn(page, { name: BOOTSTRAP_USER, password, secret: null });
  const menu = await openUserMenu(page);
  await expect(menu).toContainText('user-admin in all namespaces');
  await expect(menu).toContainText('admin in all namespaces');
  await page.keyboard.press('Escape');
  await signOutFromMenu(page);

  // The user is active with TOTP, and the new password works.
  const state = await userState(adminPage.request, BOOTSTRAP_USER);
  expect(state.state).toBe('Active');
  expect(state.mfa).toBe(true);
  await apiSignIn(page.context(), AUTH_URL, user);
});
