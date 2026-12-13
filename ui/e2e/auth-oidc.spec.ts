// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Sign-in with the dev server's fake OpenID Connect providers: a
// Google-like one (domain), an Entra-like one (groups as object IDs),
// Keycloak (full group paths, the iss parameter, sign-out at the
// provider) and GitLab (groups from userinfo). The fakes run on
// localhost while meshi is on 127.0.0.1, so each redirect goes from one
// site to another, as with a real provider.
//
// In the webkit project this spec is also the check of design section
// 5.3: the session cookie (SameSite=Strict) set by the callback, which a
// cross-site redirect reaches, must be stored and sent with the UI's
// requests. Should WebKit refuse it, the fallback is SameSite=Lax for the
// session cookie (setSessionCookie in internal/auth/httpauth/cookies.go).

import { type Page } from '@playwright/test';
import { currentSession, expect, openUserMenu, providerSignIn, signOutFromMenu, test } from './auth';

test.describe.configure({ mode: 'serial' });

const signInPage = (page: Page) => page.getByRole('heading', { name: 'Sign in to meshi' });

test('Google-like: alice is an admin, bob a viewer', async ({ page, baseURL }) => {
  await page.goto('/');
  await providerSignIn(page, 'Google (fake)', 'alice');
  await expect(page.getByTestId('user-menu')).toBeVisible();
  await expect(page.getByTestId('role-badge')).toHaveText('admin');
  expect((await currentSession(page.request, baseURL!))?.principal).toMatch(/^user:google-alice/);
  const menu = await openUserMenu(page);
  await expect(menu).toContainText('Alice Example');
  await expect(menu).toContainText('Signed in with Google (fake)');
  await page.keyboard.press('Escape');
  await signOutFromMenu(page);

  await providerSignIn(page, 'Google (fake)', 'bob');
  await expect(page.getByTestId('role-badge')).toHaveText('viewer');
  await expect(page.getByTestId('read-only-badge')).toBeVisible();
  await signOutFromMenu(page);
});

test('Entra-like: groups as object IDs give alice admin', async ({ page }) => {
  await page.goto('/');
  await providerSignIn(page, 'Example Corp (fake)', 'alice');
  await expect(page.getByTestId('role-badge')).toHaveText('admin');
  await signOutFromMenu(page);
});

test('Keycloak: the iss parameter is checked, and sign-out goes through the provider', async ({ page }) => {
  await page.goto('/');
  await providerSignIn(page, 'Keycloak (fake)', 'bob');
  await expect(page.getByTestId('role-badge')).toHaveText('viewer');

  // logout: provider sends the browser to the provider's end-session
  // endpoint, which sends it back to meshi's sign-in page.
  const meshi = new URL(page.url()).origin;
  const atProvider = page.waitForRequest((r) => r.isNavigationRequest() && new URL(r.url()).origin !== meshi);
  const menu = await openUserMenu(page);
  await menu.getByRole('menuitem', { name: 'Sign out' }).click();
  expect(new URL((await atProvider).url()).pathname).toMatch(/logout/);
  await page.waitForURL((u) => u.origin === meshi);
  await expect(signInPage(page)).toBeVisible();
});

test('GitLab: groups from userinfo give alice admin', async ({ page }) => {
  await page.goto('/');
  await providerSignIn(page, 'GitLab (fake)', 'alice');
  await expect(page.getByTestId('role-badge')).toHaveText('admin');
  await signOutFromMenu(page);
});

test('a person no binding names signs in at the provider but gets no access', async ({ page, context }) => {
  await page.goto('/');
  await providerSignIn(page, 'Google (fake)', 'carol');
  const error = page.getByTestId('sign-in-error');
  await expect(error).toContainText('You signed in, but you have no role in meshi.');
  await expect(error).toContainText(/give them this reference: [0-9a-f]+\./);
  // The address keeps no signin_error, and there is no session.
  await expect(page).toHaveURL((u) => !u.search.includes('signin_error'));
  expect((await context.cookies()).some((c) => c.name === 'meshi-session')).toBe(false);
});

test("a person outside the provider's domain or groups is restricted", async ({ page }) => {
  await page.goto('/');
  await providerSignIn(page, 'Google (fake)', 'dave');
  await expect(page.getByTestId('sign-in-error')).toContainText('Your account is not in an organization, domain or group allowed here.');
  await expect(page.getByTestId('sign-in-error')).toContainText(/Reference: [0-9a-f]+/);

  await page.goto('/');
  await providerSignIn(page, 'Example Corp (fake)', 'dave');
  await expect(page.getByTestId('sign-in-error')).toContainText('Your account is not in an organization, domain or group allowed here.');
});

test('a provider sign-in in a browser that has a session ends the old session', async ({ page, context, baseURL }) => {
  await page.goto('/');
  await providerSignIn(page, 'Google (fake)', 'alice');
  await expect(page.getByTestId('user-menu')).toBeVisible();
  const old = (await context.cookies()).find((c) => c.name === 'meshi-session');
  const oldName = (await currentSession(page.request, baseURL!))?.name;
  expect(old).toBeDefined();

  // A second sign-in started while the first session holds (a typed
  // address, as from a bookmark).
  await page.goto('/auth/login/google?return=%2F');
  await page.getByRole('button', { name: 'alice', exact: true }).click();
  await page.waitForURL((u) => u.origin === baseURL);
  await expect(page.getByTestId('user-menu')).toBeVisible();
  const now = await currentSession(page.request, baseURL!);
  expect(now?.name).not.toBe(oldName);

  const replay = await page.request.get('/api/v1/session', { headers: { Cookie: `meshi-session=${old!.value}` } });
  expect(replay.status()).toBe(401);
  await signOutFromMenu(page);
});

test('too many sign-ins from one address: the sign-in page says to wait', async ({ page }) => {
  // meshi answers the 31st provider sign-in started from an address
  // within a minute with this redirect; the page shows its sentence.
  await page.goto('/?signin_error=too_many_failures&ref=0123456789abcdef');
  const error = page.getByTestId('sign-in-error');
  await expect(error).toContainText('Too many sign-ins were started from your address. Wait a minute, then try again.');
  await expect(error).toContainText('Reference: 0123456789abcdef');
  await expect(page).toHaveURL((u) => u.search === '');
});
