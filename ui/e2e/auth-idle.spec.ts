// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The idle limit: on its own dev server, whose sessions end after
// IDLE_MINUTES without activity, the page warns a minute before, "Stay
// signed in" starts the time again, and without input the page signs out
// with the sentence that says why.

import { type APIRequestContext } from '@playwright/test';
import { aliceOf, currentSession, expect, test } from './auth';
import { IDLE_MINUTES, IDLE_URL } from './env';
import { signInAs } from './helpers';

test.use({ baseURL: IDLE_URL });

/** GET /api/v1/session's idleExpiresAt, in ms since the epoch. */
async function idleExpiresAt(request: APIRequestContext): Promise<number> {
  const r = await request.get('/api/v1/session');
  expect(r.status()).toBe(200);
  return Date.parse(((await r.json()) as { session: { idleExpiresAt: string } }).session.idleExpiresAt);
}

test('the page warns before the idle limit, Stay signed in keeps the session, and idle signs out', async ({ page, browserName }) => {
  // The warning comes at half of the limit, the sign-out at the limit;
  // twice the limit and some.
  test.setTimeout((2 * IDLE_MINUTES + 2) * 60_000);
  const limit = IDLE_MINUTES * 60_000;

  await signInAs(page, aliceOf(browserName));
  expect((await currentSession(page.request, IDLE_URL))?.principal).toBe(`user:alice-${browserName}`);

  // No input from here: the warning comes half the limit before its end.
  const dialog = page.getByRole('dialog', { name: 'You will be signed out soon' });
  await expect(dialog).toBeVisible({ timeout: limit });
  await expect(page.getByTestId('idle-dialog')).toContainText(`meshi signs you out after ${IDLE_MINUTES} minutes without activity.`);

  const before = await idleExpiresAt(page.request);
  await dialog.getByRole('button', { name: 'Stay signed in' }).click();
  await expect(dialog).toBeHidden();
  expect(await idleExpiresAt(page.request)).toBeGreaterThan(before);

  // Again no input: the warning, then the sign-in page that says why.
  await expect(dialog).toBeVisible({ timeout: limit });
  await expect(page.getByRole('heading', { name: 'Sign in to meshi' })).toBeVisible({ timeout: limit });
  await expect(page.getByRole('status')).toContainText(`You were signed out after ${IDLE_MINUTES} minutes without activity.`);
  expect(await currentSession(page.request, IDLE_URL)).toBeNull();
});
