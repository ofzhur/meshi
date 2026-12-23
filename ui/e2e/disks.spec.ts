// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// A person decides what happens to a server's disks. The dev server has
// meshi look at four servers (hack/devserver/disks.go): fsn-worker-02 has
// data that only a decision disk by disk keeps, nbg-app-01 data that stays
// when its system is replaced, hel-ci-01 an old system only, auction-01
// looks empty. Nobody decided about them. Each test leaves its server as it
// found it.

import { expect, test, type Locator, type Page } from '@playwright/test';
import { openHost, signIn } from './helpers';

// Operations run against the fake Hetzner APIs in the background.
const OPERATION_TIMEOUT = 45_000;

const DATA = { namespace: 'default', name: 'robot-demo-2345602' };
const KEEP = { namespace: 'default', name: 'robot-demo-2345604' };
const OLD_SYSTEM = { namespace: 'default', name: 'robot-demo-2345605' };
const BLANK = { namespace: 'default', name: 'robot-demo-2345610' };

test.beforeEach(async ({ page }) => {
  await signIn(page);
});

async function decisionPanel(page: Page): Promise<Locator> {
  const panel = page.getByTestId('disks-decision');
  await expect(panel.getByRole('heading', { name: 'What happens to its disks' })).toBeVisible();
  return panel;
}

/** Takes the decision back, and waits for the choice to come back. */
async function takeBack(panel: Locator) {
  await panel.getByRole('button', { name: 'Take back' }).click();
  await expect(panel.getByText('What should happen to it?')).toBeVisible();
  await expect(panel.getByTestId('decision-line')).toHaveCount(0);
}

test('an old system: erasing everything is chosen, one click decides; it is changed and taken back', async ({ page }) => {
  await openHost(page, OLD_SYSTEM);
  const panel = await decisionPanel(page);
  await expect(panel.getByRole('radio', { name: /Erase everything and start over/ })).toBeChecked();
  await expect(panel.getByTestId('decision-gone')).toContainText('Debian 12');
  const save = panel.getByRole('button', { name: 'Save the decision' });
  await expect(save).toBeEnabled();
  await save.click();

  const line = panel.getByTestId('decision-line');
  // Only an old system is lost: the decision does not run out.
  await expect(line).toHaveText(/^Decided: erase everything\. .+, \d{1,2} [A-Z][a-z]{2} \d\d:\d\d\.$/);
  await expect(panel.getByText('It starts nothing.')).toBeVisible();
  // Its disks are not free: the next user would be asked again.
  await expect(panel.getByTestId('decision-free')).toHaveCount(0);

  await panel.getByRole('button', { name: 'Change…' }).click();
  await expect(panel.getByRole('radio', { name: /Leave this server alone/ })).toHaveCount(0);
  await panel.getByRole('checkbox', { name: 'Others may use this server without asking again' }).check();
  // Only an old system is lost: no name to type, and saving says no more.
  await expect(panel.getByRole('button', { name: 'They may be erased' })).toHaveCount(0);
  const again = panel.getByRole('button', { name: 'Save the decision' });
  await expect(again).toBeEnabled();
  await again.click();
  await expect(panel.getByTestId('decision-free')).toHaveText('Others may use this server without asking again.');

  await takeBack(panel);
  await expect(panel.getByRole('radio', { name: /Erase everything and start over/ })).toBeChecked();
});

test('data: nothing is chosen for it, disk by disk leaves the data, and freeing it needs the name', async ({ page }) => {
  const host = await openHost(page, DATA);
  const panel = await decisionPanel(page);
  for (const radio of await panel.getByRole('radio').all()) await expect(radio).not.toBeChecked();
  await expect(panel.getByRole('button', { name: /^(Save the decision|They may be erased)$/ })).toHaveCount(0);

  await panel.getByRole('radio', { name: 'Choose disk by disk' }).check();
  const disks = panel.getByTestId('decision-disk');
  await expect(disks).toHaveCount(3);
  // The disk with the data stays as it is.
  await expect(disks.nth(2).getByRole('radio', { name: 'Leave as it is' })).toBeChecked();
  await expect(disks.nth(2)).toContainText('It stays as it is, and the new system does not mount it.');

  await panel.getByRole('radio', { name: /Erase everything and start over/ }).check();
  await expect(panel.getByTestId('decision-gone')).toContainText('data/pg');
  await panel.getByRole('checkbox', { name: 'Others may use this server without asking again' }).check();
  const erased = panel.getByRole('button', { name: 'They may be erased' });
  await expect(erased).toBeDisabled();
  await panel.getByLabel(`Type ${host.name} to confirm`).fill(host.name);
  await expect(erased).toBeEnabled();
  await erased.click();
  // Data is lost: the decision runs out after 30 days.
  await expect(panel.getByTestId('decision-line')).toHaveText(/^Decided: erase everything\. .+\. Until \d{1,2} [A-Z][a-z]+( \d{4})?\.$/);
  await expect(panel.getByTestId('decision-free')).toBeVisible();

  await takeBack(panel);
});

test('data that can stay: keeping it is chosen, a volume is switched, saved and taken back', async ({ page }) => {
  await openHost(page, KEEP);
  const panel = await decisionPanel(page);
  await expect(panel.getByRole('radio', { name: /^Keep the data, replace the system/ })).toBeChecked();
  const gone = panel.getByTestId('decision-gone');
  const stays = panel.getByTestId('decision-stays');
  await expect(gone).toContainText('Debian 13 on md1');
  await expect(gone).toContainText(/! \/srv 96\.5 MB, lost with it/);
  await expect(stays).toContainText('data/pg');
  await expect(stays).toContainText('at /srv/vault once somebody opens it');
  await expect(panel.getByTestId('decision-new')).toContainText("in the old root's place");
  await expect(panel.getByText('Keeping data is no backup', { exact: false })).toBeVisible();

  // The lists follow a volume that is to be erased after all, and one that stays again.
  await panel.getByRole('button', { name: 'Erase: data/pg' }).click();
  await expect(gone).toContainText('data/pg');
  await expect(stays).not.toContainText('data/pg');
  await panel.getByRole('button', { name: 'Keep it: data/pg' }).click();
  await expect(stays).toContainText('data/pg');
  await panel.getByRole('button', { name: 'Erase: data/backup' }).click();
  await expect(gone).toContainText('data/backup');

  const save = panel.getByRole('button', { name: 'Save the decision' });
  await expect(save).toBeEnabled();
  await save.click();
  await expect(panel.getByTestId('decision-line')).toHaveText(/^Decided: keep the data, replace the system\. .+\. Until \d{1,2} [A-Z][a-z]+( \d{4})?\.$/);
  await expect(gone).toContainText('data/backup');
  await expect(stays).toContainText('data/pg');
  // It can be installed, and it is for nobody else.
  await expect(panel.getByTestId('decision-keeps')).toBeVisible();
  await expect(page.getByTestId('phase-badge')).toHaveText('Pending', { timeout: OPERATION_TIMEOUT });

  await takeBack(panel);
  await expect(panel.getByRole('radio', { name: /^Keep the data, replace the system/ })).toBeChecked();
  await expect(page.getByTestId('phase-badge')).toHaveText('Available', { timeout: OPERATION_TIMEOUT });
});

test('a server whose disks look empty has nothing to decide, unless asked', async ({ page }) => {
  await openHost(page, BLANK);
  const panel = await decisionPanel(page);
  await expect(panel.getByTestId('decision-blank')).toContainText('Nothing to decide: its disks look empty.');
  await panel.getByRole('button', { name: 'Decide anyway' }).click();
  await expect(panel.getByText('What should happen to it?')).toBeVisible();
});

test('a server in use is left alone from the decision, and released so that its disks may be erased', async ({ page }) => {
  const host = await openHost(page, DATA);
  const panel = await decisionPanel(page);
  await panel.getByRole('radio', { name: /Leave this server alone: it is in use/ }).check();
  await expect(panel.getByText('Nothing is installed on it, whatever else is asked, until someone releases it.')).toBeVisible();
  await panel.getByRole('button', { name: 'Leave it alone…' }).click();
  const hold = page.getByRole('dialog', { name: `Leave ${host.title} alone?` });
  await hold.getByRole('button', { name: 'Leave it alone' }).click();
  await expect(hold).toBeHidden();
  await expect(page.getByTestId('phase-badge')).toHaveText('Held', { timeout: OPERATION_TIMEOUT });
  await expect(panel.getByTestId('decision-left-alone')).toBeVisible();

  const banner = page.getByTestId('held-banner');
  await banner.getByRole('button', { name: 'Release…' }).click();
  const release = page.getByRole('dialog', { name: `Release ${host.title}?` });
  await expect(release.getByRole('radio', { name: 'Whoever uses it next decides what happens to them' })).toBeChecked();
  await release.getByRole('radio', { name: /They may be erased, by others too/ }).check();
  const confirm = release.getByRole('button', { name: 'Release, and they may be erased' });
  await expect(confirm).toBeDisabled();
  await release.getByRole('textbox').last().fill(host.name);
  await expect(confirm).toBeEnabled();
  await confirm.click();
  await expect(banner).toBeHidden({ timeout: OPERATION_TIMEOUT });
  await expect(page.getByTestId('phase-badge')).toHaveText('Available');
  await expect(panel.getByTestId('decision-free')).toBeVisible();

  await takeBack(panel);
});
