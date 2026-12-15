// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, test, type APIRequestContext, type Page } from '@playwright/test';
import { ADMIN_TOKEN, VIEWER_TOKEN } from './env';
import { hostLink, monthlyEuros, openHost, settled, signIn } from './helpers';

// legacy-web-01: a Robot server cancelled at the ISP, which Robot still
// lists until its term ends (paid until the end of the month).
const LEGACY = { namespace: 'default', name: 'robot-demo-2345609' };
const LEGACY_API = `/api/v1/hosts/${LEGACY.namespace}/${LEGACY.name}`;
const REASON = 'Cancelled at Hetzner; the term ends on 31 December';

const headers = { Authorization: `Bearer ${ADMIN_TOKEN}` };

/**
 * Waits until no host of a deleted account is left: the dev server's
 * stand-in for the garbage collector deletes them a moment after their
 * account (accounts.spec.ts deletes one), and until then they count in
 * the cost.
 */
async function noOrphans(request: APIRequestContext) {
  await expect
    .poll(async () => {
      const hosts = (await (await request.get('/api/v1/hosts', { headers })).json()) as { items: { account: string }[] };
      const accounts = (await (await request.get('/api/v1/accounts', { headers })).json()) as { items: { name: string }[] };
      const names = new Set(accounts.items.map((a) => a.name));
      return hosts.items.filter((h) => !names.has(h.account)).length;
    })
    .toBe(0);
}

/** Puts the host back as the dev server had it: not archived, no price of its own. */
async function putBack(request: APIRequestContext) {
  const host = (await (await request.get(LEGACY_API, { headers })).json()) as { archive: unknown; price: { source: string } | null };
  if (host.archive) expect((await request.delete(`${LEGACY_API}/archive`, { headers })).ok()).toBe(true);
  if (host.price?.source === 'manual') expect((await request.patch(LEGACY_API, { headers, data: { price: null } })).ok()).toBe(true);
}

/** Sets a price of the host's own on its page. */
async function setPrice(page: Page, amount: string) {
  const price = page.getByTestId('host-price');
  await price.getByRole('button', { name: 'Edit the price' }).click();
  await page.getByRole('dialog').getByLabel('Amount').fill(amount);
  await page.getByRole('dialog').getByRole('button', { name: 'Save' }).click();
  await expect(page.getByText('Price saved', { exact: true })).toBeVisible();
  await expect(price).toContainText(`€${amount}.00/mo`);
}

test.beforeEach(async ({ page }) => {
  await signIn(page);
});

test.afterEach(async ({ request }) => {
  await putBack(request);
});

test('an archived server leaves the hosts and the cost, stays in the archive, and comes back', async ({ page, browser, request }) => {
  await noOrphans(request);
  const before = await monthlyEuros(page);
  await openHost(page, LEGACY);
  await setPrice(page, '44');
  await expect.poll(() => monthlyEuros(page)).toBeCloseTo(before + 44, 2);

  // Archive it with a reason. The ISP says it is cancelled: no warning
  // that it may still be billed.
  await openHost(page, LEGACY);
  await page.getByTestId('archive-panel').getByRole('button', { name: 'Archive…' }).click();
  const dialog = page.getByRole('dialog', { name: 'Archive legacy-web-01?' });
  await expect(dialog.getByTestId('archive-still-billed')).toHaveCount(0);
  await dialog.getByLabel('Reason (optional)').fill(REASON);
  await dialog.getByRole('button', { name: 'Archive', exact: true }).click();
  await expect(page.getByText('Host archived', { exact: true })).toBeVisible();
  const banner = page.getByTestId('archived-banner');
  await expect(banner.getByTestId('archive-reason')).toHaveText(REASON);
  await expect(banner).toContainText('The ISP still lists the server (cancelled).');
  await expect(page.getByTestId('phase-badge')).toHaveText('Archived');
  await expect(page.getByRole('group', { name: 'Host actions' })).toHaveCount(0);
  await expect(page.getByTestId('history-panel').getByTestId('history-entry').first()).toHaveAttribute('data-type', 'Archived');

  // It leaves the hosts table and the monthly cost; the summary links to the archive.
  await expect.poll(() => monthlyEuros(page)).toBeCloseTo(before, 2);
  await settled(page);
  await expect(hostLink(page, LEGACY)).toHaveCount(0);
  await expect(page.getByTestId('archived-link')).toContainText('1 archived');
  await expect(page.getByTestId('archived-listed')).toContainText('1 archived host the ISP still lists');

  // The archive has it, with the reason, the listing and the price it had.
  await page.getByTestId('archived-link').click();
  await expect(page).toHaveURL((u) => u.pathname === '/archive');
  const row = page.getByTestId('archive-row').filter({ has: page.getByRole('link', { name: 'legacy-web-01' }) });
  await expect(row.getByTestId('archive-reason')).toHaveText(REASON);
  await expect(row.getByTestId('archive-removed')).toHaveText('still listed (cancelled)');
  await expect(row).toContainText('€44.00/mo');
  await expect(row).toContainText('by token:admin');

  // A viewer sees the archive, but can neither restore nor archive.
  const viewer = await browser.newPage();
  try {
    await signIn(viewer, VIEWER_TOKEN, '/archive');
    await expect(viewer.getByRole('heading', { level: 1, name: 'Archive' })).toBeVisible();
    await expect(viewer.getByTestId('archive-row').filter({ hasText: 'legacy-web-01' })).toBeVisible();
    await expect(viewer.getByRole('button', { name: /^Restore/ })).toHaveCount(0);
    await viewer.getByRole('link', { name: 'legacy-web-01' }).click();
    await expect(viewer.getByTestId('archived-banner')).toBeVisible();
    await expect(viewer.getByRole('button', { name: /^Restore/ })).toHaveCount(0);
    await expect(viewer.getByTestId('archive-panel')).toHaveCount(0);
  } finally {
    await viewer.close();
  }

  // Restore it from the archive, and take its price away again.
  await row.getByRole('button', { name: 'Restore legacy-web-01' }).click();
  await expect(page.getByText('Host restored', { exact: true })).toBeVisible();
  await expect(row).toHaveCount(0);
  await openHost(page, LEGACY);
  await expect(page.getByTestId('archived-banner')).toHaveCount(0);
  await expect(page.getByTestId('history-panel').getByTestId('history-entry').first()).toHaveAttribute('data-type', 'Restored');
  await expect.poll(() => monthlyEuros(page)).toBeCloseTo(before + 44, 2);
  await openHost(page, LEGACY);
  await page.getByTestId('host-price').getByRole('button', { name: 'Edit the price' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Remove your price' }).click();
  await expect(page.getByText('Price removed', { exact: true })).toBeVisible();
  await expect.poll(() => monthlyEuros(page)).toBeCloseTo(before, 2);
  await expect(page.getByTestId('archived-link')).toHaveCount(0);
});
