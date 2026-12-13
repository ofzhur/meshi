// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// meshi in auth mode none behind an authenticating proxy (e2e/auth-proxy.mjs):
// the proxy names the person in a header and adds an Authorization header
// of its own. The UI works without a sign-in, the audit log names the
// person, and a write without X-Meshi-CSRF is refused although the
// request carries an Authorization header.

import { type Page } from '@playwright/test';
import { auditSince, errorCode, expect, test } from './auth';
import { NONE_PORT, PROXY_PERSON, PROXY_URL } from './env';

test.use({ baseURL: PROXY_URL });
test.describe.configure({ mode: 'serial' });

const PRINCIPAL = `proxy:${PROXY_PERSON}`;
const SYNC = '/api/v1/accounts/default/robot-demo/sync';

async function openHosts(page: Page) {
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Sign in to meshi' })).toHaveCount(0);
  await expect(page.getByRole('link', { name: 'Accounts', exact: true })).toBeVisible();
}

test('the UI works without a sign-in, and the audit log names the person', async ({ page }) => {
  await openHosts(page);
  await expect(page.getByTestId('user-menu')).toHaveCount(0);
  const info = (await (await page.request.get('/api/v1/info')).json()) as { authMode: string; principal: { name: string } };
  expect(info.authMode).toBe('none');
  expect(info.principal.name).toBe(PRINCIPAL);

  const since = Date.now();
  await page.getByRole('link', { name: 'Accounts', exact: true }).click();
  const card = page.getByRole('region', { name: 'Account robot-demo' });
  await card.getByRole('button', { name: 'Sync now' }).click();
  await expect
    .poll(() =>
      auditSince(since, NONE_PORT).find((e) => e.event === 'api.write' && e.target?.name === 'robot-demo'),
    )
    .toMatchObject({ outcome: 'success', actor: { name: PRINCIPAL } });
});

test('a write without X-Meshi-CSRF is refused although the proxy adds an Authorization header', async ({ page }) => {
  await openHosts(page);
  const since = Date.now();
  const r = await page.request.post(SYNC);
  expect(r.status()).toBe(403);
  expect(await errorCode(r)).toBe('csrf_header_missing');

  // The page's own fetch without the header: refused too.
  const status = await page.evaluate(async (path) => (await fetch(path, { method: 'POST' })).status, SYNC);
  expect(status).toBe(403);

  await expect
    .poll(() => auditSince(since, NONE_PORT).filter((e) => e.event === 'access.denied' && e.reason === 'csrf_header_missing').length)
    .toBeGreaterThanOrEqual(2);
});
