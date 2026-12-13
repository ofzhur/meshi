// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Sign-in with the dev server's fake GitHub (an OAuth App): the
// organization example-org, and its teams meshi-admins and meshi-viewers,
// which the provider's bindings name.

import { currentSession, expect, openUserMenu, providerSignIn, signOutFromMenu, test } from './auth';

test.describe.configure({ mode: 'serial' });

const GITHUB = 'GitHub (fake)';
const GITHUB_RESTRICTED =
  "Your account is not in an organization or team allowed here, or the organization has not approved meshi's OAuth app or needs you to authorize it for single sign-on.";

test('a member of the admins team is an admin, of the viewers team a viewer', async ({ page, baseURL }) => {
  await page.goto('/');
  await providerSignIn(page, GITHUB, 'alice');
  await expect(page.getByTestId('role-badge')).toHaveText('admin');
  expect((await currentSession(page.request, baseURL!))?.principal).toMatch(/^user:github-alice/);
  const menu = await openUserMenu(page);
  await expect(menu).toContainText('Signed in with GitHub (fake)');
  await page.keyboard.press('Escape');
  await signOutFromMenu(page);

  await providerSignIn(page, GITHUB, 'bob');
  await expect(page.getByTestId('role-badge')).toHaveText('viewer');
  await expect(page.getByTestId('read-only-badge')).toBeVisible();
  await signOutFromMenu(page);
});

test('a member of the organization in no bound team gets no access', async ({ page }) => {
  await page.goto('/');
  await providerSignIn(page, GITHUB, 'carol');
  await expect(page.getByTestId('sign-in-error')).toContainText('You signed in, but you have no role in meshi.');
  await expect(page.getByTestId('user-menu')).toHaveCount(0);
});

test('someone outside the organization is restricted', async ({ page }) => {
  await page.goto('/');
  await providerSignIn(page, GITHUB, 'dave');
  await expect(page.getByTestId('sign-in-error')).toContainText(GITHUB_RESTRICTED);
  await expect(page.getByTestId('sign-in-error')).toContainText(/Reference: [0-9a-f]+/);
});

test('a pending invitation to the organization is refused', async ({ page }) => {
  await page.goto('/');
  await providerSignIn(page, GITHUB, 'erin');
  await expect(page.getByTestId('sign-in-error')).toContainText(GITHUB_RESTRICTED);
  await expect(page.getByTestId('user-menu')).toHaveCount(0);
});
