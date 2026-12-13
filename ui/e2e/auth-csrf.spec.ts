// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The CSRF guard with sessions: an unsafe request without X-Meshi-CSRF: 1,
// or from another origin, is refused with 403, on an ordinary route and
// on the first sign-in step, and the refusal is in the audit log.

import { type Page } from '@playwright/test';
import { CSRF, auditSince, currentSession, errorCode, expect, freshContext, test } from './auth';
import { AUTH_URL } from './env';

test.describe.configure({ mode: 'serial' });

const SYNC = '/api/v1/accounts/default/robot-demo/sync';
const LOGIN = '/api/v1/auth/login/password';
const EVIL = 'https://evil.example';

/** A POST from the page's own JavaScript, as the UI sends it, with or without X-Meshi-CSRF. */
async function pagePost(page: Page, path: string, withHeader: boolean, body?: unknown) {
  return page.evaluate(
    async ({ path, withHeader, body }) => {
      const headers: Record<string, string> = { 'Content-Type': 'application/json' };
      if (withHeader) headers['X-Meshi-CSRF'] = '1';
      const r = await fetch(path, { method: 'POST', headers, body: body === undefined ? undefined : JSON.stringify(body), credentials: 'same-origin' });
      const text = await r.text();
      let code = '';
      try {
        code = (JSON.parse(text) as { error?: { code?: string } }).error?.code ?? '';
      } catch {
        // Not JSON.
      }
      return { status: r.status, code };
    },
    { path, withHeader, body },
  );
}

test('a write without X-Meshi-CSRF, or from another origin, is refused', async ({ adminPage }) => {
  const since = Date.now();
  await adminPage.goto('/');
  await expect(adminPage.getByTestId('user-menu')).toBeVisible();

  expect(await pagePost(adminPage, SYNC, false)).toEqual({ status: 403, code: 'csrf_header_missing' });
  const ok = await pagePost(adminPage, SYNC, true);
  expect(ok.status, 'sync with the header').toBeLessThan(300);

  // The session cookie and the header from another origin: refused.
  const evil = await adminPage.request.post(SYNC, { headers: { ...CSRF, Origin: EVIL } });
  expect(evil.status()).toBe(403);
  expect(await errorCode(evil)).toBe('forbidden');

  // Signing out is a write too.
  expect(await pagePost(adminPage, '/api/v1/auth/logout', false)).toEqual({ status: 403, code: 'csrf_header_missing' });
  expect(await currentSession(adminPage.request, AUTH_URL)).not.toBeNull();

  await expect
    .poll(() => auditSince(since).filter((e) => e.event === 'access.denied' && e.reason === 'csrf_header_missing').length)
    .toBeGreaterThanOrEqual(2);
  const denied = auditSince(since).find((e) => e.event === 'access.denied' && e.reason === 'forbidden');
  expect(denied?.details?.path).toBe(SYNC);
});

test('the first sign-in step without X-Meshi-CSRF, or from another origin, is refused', async ({ browser, browserName }) => {
  const context = await freshContext(browser);
  const page = await context.newPage();
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Sign in to meshi' })).toBeVisible();
  const body = { username: `nobody-csrf-${browserName}`, password: 'Not-the-password-2026' };

  expect(await pagePost(page, LOGIN, false, body)).toEqual({ status: 403, code: 'csrf_header_missing' });

  const evil = await context.request.post(LOGIN, { headers: { ...CSRF, Origin: EVIL }, data: body });
  expect(evil.status()).toBe(403);
  expect(await errorCode(evil)).toBe('forbidden');

  // With the header and from meshi's own page, the step goes on: it
  // answers for a user that does not exist as for one that does.
  expect(await pagePost(page, LOGIN, true, body)).toEqual({ status: 200, code: '' });
  await context.close();
});
