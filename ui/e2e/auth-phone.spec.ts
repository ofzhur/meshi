// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// As phone.spec.ts, with sign-in sessions, where the bar at the top has the
// namespaces, the user menu and Administration as well, and without a
// sign-in, where it has least.

import { test } from './auth';
import { PROXY_URL } from './env';
import { expectFits, PHONE } from './helpers';

test('no page scrolls sideways on a phone, the administration neither', async ({ adminPage }) => {
  await adminPage.setViewportSize(PHONE);
  await expectFits(adminPage, '/', 'Hosts');
  // A host of each kind; the first has an install that offers the reverse DNS.
  await expectFits(adminPage, '/hosts/default/robot-demo-2345607', 'fsn-arm-01');
  await expectFits(adminPage, '/hosts/default/cloud-demo-51000003', 'api-fsn-1');
  await expectFits(adminPage, '/accounts', 'Accounts');
  await expectFits(adminPage, '/profiles', 'OS profiles');
  for (const tab of ['users', 'role-bindings', 'sessions', 'identity-providers', 'identity-providers/corp', 'roles', 'settings']) {
    await expectFits(adminPage, `/admin/${tab}`, 'Administration');
  }
});

test('nor does it without a sign-in', async ({ page }) => {
  await page.setViewportSize(PHONE);
  await expectFits(page, `${PROXY_URL}/`, 'Hosts');
});
