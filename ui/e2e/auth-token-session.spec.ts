// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// A shared token with sign-in sessions on: typed into the sign-in page,
// it becomes a session cookie, and the tab keeps no token.

import { type Page } from '@playwright/test';
import { ADMIN_TOKEN, VIEWER_TOKEN } from './env';
import { currentSession, expect, openUserMenu, signOutFromMenu, test } from './auth';

test.describe.configure({ mode: 'serial' });

async function signInWithToken(page: Page, token: string) {
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Sign in to meshi' })).toBeVisible();
  await page.getByRole('button', { name: 'Use an API token' }).click();
  const form = page.getByRole('form', { name: 'Sign in with an API token' });
  await form.getByRole('textbox', { name: 'API token' }).fill(token);
  await form.getByRole('button', { name: 'Sign in', exact: true }).click();
}

test('a shared token makes a session; a reload keeps it; sign-out ends it', async ({ page, context, baseURL }) => {
  await signInWithToken(page, ADMIN_TOKEN);
  await expect(page.getByTestId('user-menu')).toBeVisible();
  await expect(page.getByTestId('role-badge')).toHaveText('admin');
  await expect(page.getByRole('heading', { level: 1, name: 'Hosts' })).toBeVisible();

  // The session is an HttpOnly, SameSite=Strict cookie; the token is not
  // kept in the tab.
  const cookies = await context.cookies();
  const session = cookies.find((c) => c.name === 'meshi-session');
  expect(session, 'the session cookie').toBeDefined();
  expect(session!.httpOnly).toBe(true);
  expect(session!.sameSite).toBe('Strict');
  expect(session!.value).not.toContain(ADMIN_TOKEN);
  const stored = await page.evaluate(() => JSON.stringify({ ...sessionStorage }) + JSON.stringify({ ...localStorage }));
  expect(stored).not.toContain(ADMIN_TOKEN);

  const menu = await openUserMenu(page);
  await expect(menu).toContainText('API token (admin)');
  await page.keyboard.press('Escape');

  // A reload keeps the session.
  await page.reload();
  await expect(page.getByTestId('user-menu')).toBeVisible();
  const before = await currentSession(page.request, baseURL!);
  expect(before?.principal).toBe('token:admin');

  // Sign-out ends it: the old cookie no longer works.
  await signOutFromMenu(page);
  await page.reload();
  await expect(page.getByRole('heading', { name: 'Sign in to meshi' })).toBeVisible();
  const replay = await page.request.get('/api/v1/session', {
    headers: { Cookie: `meshi-session=${session!.value}` },
  });
  expect(replay.status()).toBe(401);
});

test('the viewer token makes a read-only session', async ({ page }) => {
  await signInWithToken(page, VIEWER_TOKEN);
  await expect(page.getByTestId('role-badge')).toHaveText('viewer');
  await expect(page.getByTestId('read-only-badge')).toBeVisible();
  await signOutFromMenu(page);
});

test('a token meshi does not know is refused', async ({ page }) => {
  await signInWithToken(page, 'e2e-not-a-token-of-this-meshi-0123456789');
  await expect(page.getByText(/did not accept this token/)).toBeVisible();
  await expect(page.getByTestId('user-menu')).toHaveCount(0);
});
