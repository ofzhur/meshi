// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, test } from '@playwright/test';
import { VIEWER_TOKEN } from './env';
import { hostRows, signIn } from './helpers';

test('an admin signs in, sees the inventory and signs out', async ({ page }) => {
  await page.goto('/');
  await expect(page.getByRole('form', { name: 'Sign in' })).toBeVisible();

  await signIn(page);
  await expect(page.getByTestId('role-badge')).toHaveText('admin');
  await expect(page.getByTestId('read-only-badge')).toHaveCount(0);
  await expect(page.getByRole('heading', { level: 1, name: 'Hosts' })).toBeVisible();
  await hostRows(page);

  await page.getByRole('button', { name: 'Sign out' }).click();
  await expect(page.getByRole('form', { name: 'Sign in' })).toBeVisible();
  // The token went with the session: a reload stays signed out.
  await page.reload();
  await expect(page.getByRole('form', { name: 'Sign in' })).toBeVisible();
});

test('the sign-in page credits the project, without the version', async ({ page }) => {
  await page.goto('/');
  const card = page.getByTestId('sign-in-card');
  await expect(card).toBeVisible();
  const credit = page.getByTestId('project-credit');
  await expect(credit).toContainText('meshi by Oleg Zhurko');
  await expect(credit.getByRole('link')).toHaveCount(1);
  // Not followed: CI has no network outside.
  const source = credit.getByRole('link', { name: /^Source on GitHub/ });
  await expect(source).toHaveAttribute('href', 'https://github.com/ofzhur/meshi');
  await expect(source).toHaveAttribute('target', '_blank');
  await expect(source).toHaveAttribute('rel', 'noopener noreferrer');
  // Under the card.
  const cardBox = await card.boundingBox();
  const creditBox = await credit.boundingBox();
  expect(cardBox && creditBox && creditBox.y >= cardBox.y + cardBox.height).toBe(true);
});

test('a token the API does not know is refused', async ({ page }) => {
  await page.goto('/');
  await page.getByLabel('API token').fill('e2e-not-a-token');
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByText(/did not accept this token/)).toBeVisible();
  await expect(page.getByTestId('role-badge')).toHaveCount(0);
});

test('a viewer sees everything and can change nothing', async ({ page }) => {
  await signIn(page, VIEWER_TOKEN);
  await expect(page.getByTestId('role-badge')).toHaveText('viewer');
  await expect(page.getByTestId('read-only-badge')).toBeVisible();

  // Hosts: no selection, so no bulk actions.
  const rows = await hostRows(page);
  await expect(page.getByRole('checkbox', { name: /^Select / })).toHaveCount(0);

  // A host: no actions, no deletion, settings and labels read-only.
  await rows.first().getByRole('link').first().click();
  await expect(page.getByTestId('hardware-panel')).toBeVisible();
  await expect(page.getByRole('group', { name: 'Host actions' })).toHaveCount(0);
  await expect(page.getByRole('switch', { name: 'Maintenance' })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Add label' })).toHaveCount(0);
  await expect(page.getByRole('button', { name: /Delete from inventory/ })).toHaveCount(0);

  // Accounts: listed, without controls; a public key and its name at the ISP
  // can be copied.
  await page.getByRole('link', { name: 'Accounts', exact: true }).click();
  await expect(page.getByTestId('account-card').first()).toBeVisible();
  await expect(page.getByRole('button', { name: 'Add account' })).toHaveCount(0);
  await expect(page.getByTestId('account-card').getByRole('button', { name: /^(?!Copy )/ })).toHaveCount(0);
});
