// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// No page scrolls sideways on a phone. auth-phone.spec.ts looks at the
// administration, and at the bar at the top with sign-in sessions.

import { expect, test } from '@playwright/test';
import { ADMIN_TOKEN } from './env';
import { expectFits, PHONE, signIn } from './helpers';

const headers = { Authorization: `Bearer ${ADMIN_TOKEN}` };

test.use({ viewport: PHONE });

test('the hosts, the accounts, the OS profiles and the archive fit a phone', async ({ page, request }) => {
  // What a new dev server does not have: a profile of one's own, a price
  // set by hand, an archived host (as in archive.spec.ts) and an account
  // with a word longer than the window.
  const profile = `e2e-phone-${Date.now().toString(36)}`;
  const priced = '/api/v1/hosts/default/robot-demo-2345601';
  const archived = '/api/v1/hosts/default/robot-demo-2345609';
  const account = '/api/v1/accounts/default/robot-demo';
  const { description } = (await (await request.get(account, { headers })).json()) as { description: string };
  const link = 'https://wiki.example.com/infrastructure/hetzner/robot/production/frankfurt/accounts#contacts';
  await signIn(page);
  try {
    const yaml = 'os: ubuntu-24.04\ndisks: lvm-linear\nusers: [ump]\n';
    const made = await request.post('/api/v1/osprofiles', { headers, data: { namespace: 'default', name: profile, yaml } });
    expect(made.status()).toBe(201);
    expect((await request.patch(priced, { headers, data: { price: { amount: 49, currency: 'EUR', period: 'month' } } })).ok()).toBe(true);
    expect((await request.post(`${archived}/archive`, { headers, data: { reason: 'e2e: fits a phone' } })).ok()).toBe(true);
    expect((await request.patch(account, { headers, data: { description: link } })).ok()).toBe(true);

    await expectFits(page, '/', 'Hosts');
    await expect(page.getByTestId('price-cell').filter({ hasText: '(yours)' }).first()).toBeAttached();
    await expectFits(page, '/accounts', 'Accounts');
    await expect(page.getByText(link)).toBeVisible();
    await expectFits(page, '/profiles', 'OS profiles');
    await expect(page.getByRole('row', { name: `Profile ${profile}` })).toBeAttached();
    await expectFits(page, '/archive', 'Archive');
    await expect(page.getByTestId('archive-row').first()).toBeAttached();
  } finally {
    expect([204, 404]).toContain((await request.delete(`/api/v1/osprofiles/default/${profile}`, { headers })).status());
    expect((await request.patch(priced, { headers, data: { price: null } })).ok()).toBe(true);
    expect((await request.patch(account, { headers, data: { description } })).ok()).toBe(true);
    const host = (await (await request.get(archived, { headers })).json()) as { archive: unknown };
    if (host.archive) expect((await request.delete(`${archived}/archive`, { headers })).ok()).toBe(true);
  }
});

test('the page of each host fits a phone', async ({ page, request }) => {
  test.slow();
  await signIn(page);
  const hosts = (await (await request.get('/api/v1/hosts', { headers })).json()) as { items: { namespace: string; name: string; serverName: string }[] };
  expect(hosts.items.length).toBeGreaterThan(0);
  for (const h of hosts.items) await expectFits(page, `/hosts/${h.namespace}/${h.name}`, h.serverName || h.name);
});
