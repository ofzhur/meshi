// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What the UI says of the second factor: the settings page of each way to sign
// in, the set-up of an app of what the app does with its codes and of a clock
// that is wrong, and the shared admin token of itself.

import { CSRF, expect, localForm, openUserMenu, serverOf, signOutFromMenu, submitPassword, test, uniqueName } from './auth';
import { ADMIN_TOKEN } from './env';
import { codeAt, freshCode, stepAt } from './totp';

test('the settings page says of each way to sign in what stands against a stolen password or session', async ({ adminPage }) => {
  await adminPage.goto('/admin/settings');
  await expect(adminPage.getByTestId('two-factor-local')).toHaveText('required');
  // As hack/devserver sets it.
  await expect(adminPage.getByTestId('code-valid-for')).toHaveText('60 minutes (sessions.codeValidFor)');
  const ways = adminPage.getByRole('table', { name: 'Ways to sign in' });
  await expect(ways.getByRole('row', { name: 'Local users' })).toContainText('Nobody signs in without one.');
  await expect(ways.getByRole('row', { name: 'GitHub (fake)' })).toContainText('meshi cannot see whether there was one');
  await expect(ways.getByRole('row', { name: 'GitHub (fake)' })).toContainText('meshi cannot ask them: an open session of theirs is enough.');
  await expect(ways.getByRole('row', { name: 'Keycloak (fake)' })).toContainText('They sign in at Keycloak (fake) again');
  await expect(ways.getByRole('row', { name: 'Shared tokens' })).toContainText('A token cannot make these changes.');

  // It is on, and several people can manage access: the users page says nothing.
  await adminPage.goto('/admin/users');
  await expect(adminPage.getByTestId('user-row').first()).toBeVisible();
  await expect(adminPage.getByTestId('two-factor-off')).toHaveCount(0);
  await expect(adminPage.getByTestId('only-manager')).toHaveCount(0);
});

test('the settings page shows on a phone too for whom an open session is enough', async ({ adminPage }) => {
  await adminPage.setViewportSize({ width: 390, height: 844 });
  await adminPage.goto('/admin/settings');
  const ways = adminPage.getByRole('table', { name: 'Ways to sign in' });
  await expect(ways.getByText('meshi cannot ask them: an open session of theirs is enough.').first()).toBeVisible();
  await expect(ways.getByText('Before a change of who may do what').filter({ visible: true }).first()).toBeVisible();
  // Nothing of the table is to be scrolled to, and the setting's name is within the page.
  expect(await ways.evaluate((table) => table.parentElement!.scrollWidth - table.parentElement!.clientWidth)).toBe(0);
  const right = (testId: string) => adminPage.getByTestId(testId).evaluate((e) => e.getBoundingClientRect().right);
  expect(await right('code-valid-for')).toBeLessThanOrEqual(await right('second-factor'));
});

test('setting up an app says how far a phone with a wrong clock is off, and does not take its code', async ({ page, adminPage, browserName }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const name = uniqueName('e2e-clock', browserName);
  const r = await adminPage.request.post('/api/v1/users', { headers: CSRF, data: { name, displayName: `E2E ${name}` } });
  expect(r.status()).toBe(201);
  const { temporaryPassword } = (await r.json()) as { temporaryPassword: string };

  await page.goto('/');
  await submitPassword(page, name, temporaryPassword);
  const setup = page.getByRole('form', { name: 'Set up two-factor authentication' });
  await expect(setup).toContainText('Google Authenticator can keep its codes in your Google Account');
  await expect(setup).toBeFocused();
  const secret = ((await setup.getByTestId('totp-secret').textContent()) ?? '').replace(/\s+/g, '');

  // The code of a phone whose clock is four minutes behind.
  await setup.getByLabel('Code', { exact: true }).fill(codeAt(secret, stepAt(Date.now()) - 8));
  await setup.getByRole('button', { name: 'Confirm' }).click();
  await expect(setup.getByRole('alert')).toHaveText(
    /^The code does not match now: it was right [45] minutes ago\. If your app shows it at this moment, your phone and this server are about [45] minutes apart\. The server has \d\d:\d\d:\d\d UTC\. /,
  );
  // The whole of it, on a phone too: what helps stands at its end.
  await expect(setup.getByRole('alert')).toBeInViewport({ ratio: 1 });

  await setup.getByLabel('Code', { exact: true }).fill(await freshCode(serverOf(page), secret));
  await setup.getByRole('button', { name: 'Confirm' }).click();
  await expect(page.getByRole('heading', { name: 'Save your recovery codes' })).toBeVisible();
  await expect(page.getByRole('group', { name: 'Save your recovery codes' })).toBeFocused();
  await expect(page.getByTestId('sign-in-card')).toContainText('worth as much as the phone');
});

test('a session with the shared admin token says what it is, once on the hosts page and always in its menu', async ({ page }) => {
  await page.goto('/');
  await expect(localForm(page)).toBeVisible();
  await page.getByRole('button', { name: 'Use an API token' }).click();
  const form = page.getByRole('form', { name: 'Sign in with an API token' });
  await form.getByRole('textbox', { name: 'API token' }).fill(ADMIN_TOKEN);
  await form.getByRole('button', { name: 'Sign in', exact: true }).click();

  const note = page.getByTestId('token-note');
  await expect(note).toContainText('People can sign in to this meshi with an account of their own.');
  await note.getByRole('button', { name: 'Close, and do not show it again' }).click();
  await page.reload();
  await expect(page.getByTestId('host-row').first()).toBeVisible();
  await expect(note).toHaveCount(0);

  const menu = await openUserMenu(page);
  await expect(menu).toContainText('This is the shared admin token: no name, no second factor.');
  await menu.getByRole('menuitem', { name: 'Accounts for people…' }).click();
  const dialog = page.getByRole('dialog', { name: 'The shared admin token' });
  await expect(dialog).toContainText('leave this token to scripts');
  await dialog.getByRole('button', { name: 'Close' }).last().click();
  await signOutFromMenu(page);
});
