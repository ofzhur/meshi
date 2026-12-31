// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { readFile } from 'node:fs/promises';
import { expect, test } from '@playwright/test';
import { ADMIN_TOKEN, SPARE, talosFile } from './env';
import { signIn } from './helpers';
import { apiOf, ended, eraseDecided, pageOf, read } from './rescue';

test('Talos goes on a server with the file for its machine, and not with a wrong one', async ({ page, request }) => {
  test.setTimeout(8 * 60_000);
  await ended(request);
  await eraseDecided(request);
  const config = await readFile(talosFile(), 'utf8');
  const token = /token: (\S+)/.exec(config)?.[1] ?? '';
  expect(token).not.toBe('');
  const asked: { check: boolean; body: Record<string, unknown> }[] = [];
  page.on('request', (r) => {
    const url = new URL(r.url());
    if (r.method() === 'POST' && url.pathname === `${apiOf(SPARE)}/actions`) {
      asked.push({ check: url.search === '?dryRun=true', body: r.postDataJSON() as Record<string, unknown> });
    }
  });

  await signIn(page, ADMIN_TOKEN, pageOf(SPARE));
  await page.getByRole('button', { name: 'More actions' }).click();
  await page.getByRole('menuitem', { name: 'Install OS…' }).click();
  const dialog = page.getByRole('dialog', { name: `Install an operating system on ${SPARE.title}` });
  await expect(dialog.getByTestId('decision-line')).toBeVisible();
  await dialog.getByRole('button', { name: 'Next' }).click();
  await dialog.getByRole('radio', { name: 'ubuntu-24.04' }).check();
  const file = dialog.getByLabel('Machine configuration');
  await expect(file).toHaveCount(0);
  await dialog.getByRole('radio', { name: 'talos-1.15' }).check();
  await dialog.getByLabel('Host name of the new system').fill('cp-01');

  // Another file of the same cluster's folder: what is wrong stands at the field, and nothing starts.
  const choosing = page.waitForEvent('filechooser');
  await dialog.getByRole('button', { name: 'Choose a file…' }).click();
  await (await choosing).setFiles({ name: 'kubeconfig.yaml', mimeType: 'application/yaml', buffer: Buffer.from('apiVersion: v1\nkind: Config\nclusters: []\n') });
  await expect(file).toHaveValue(/kind: Config/);
  await dialog.getByRole('button', { name: 'Next' }).click();
  await expect(file).toHaveAccessibleDescription(/^the machine configuration is not complete: no document has version: v1alpha1 and machine/);
  await expect(file).toBeInViewport();
  // Next was off while meshi checked, and a browser takes the focus from a button that is off.
  await expect(file).toBeFocused();

  await dialog.locator('input[type=file]').setInputFiles(talosFile());
  await expect(file).toHaveValue(config);
  await dialog.getByRole('button', { name: 'Next' }).click();
  const last = page.getByRole('dialog', { name: `Install Talos 1.15 on ${SPARE.title}` });
  await expect(last.getByTestId('install-steps')).toContainText(
    'Talos 1.15 is installed on one disk, as a control plane of the cluster "example" at https://192.0.2.10:6443, and the server starts it.',
  );
  await last.getByLabel(`Type ${SPARE.name} to confirm`).fill(SPARE.name);
  const answer = page.waitForResponse((r) => new URL(r.url()).pathname === `${apiOf(SPARE)}/actions` && r.request().method() === 'POST');
  await last.getByRole('button', { name: /^Erase .* and install$/ }).click();
  const { operation } = (await (await answer).json()) as { operation: { id: string } };
  await expect(last).toBeHidden();
  expect(await ended(request, SPARE, operation.id)).toBe('install Succeeded');
  expect(await read(request)).toMatchObject({ phase: 'Held', disks: { word: 'not-looked' } });

  // Neither check had the name that starts an install, and only the last request did.
  expect(asked.map((a) => [a.check, 'confirm' in a.body])).toEqual([
    [true, false],
    [true, false],
    [false, true],
  ]);
  expect(asked.at(-1)?.body).toMatchObject({ action: 'install', confirm: SPARE.name, machineConfig: config, params: { profile: 'talos-1.15', hostname: 'cp-01' } });

  // How to go on, and that nobody gets in over SSH.
  const entry = page.getByTestId('installs-panel').getByTestId('install-entry').first();
  await expect(entry).toContainText('Talos (v1.15.0)');
  await expect(entry).toContainText('Talos (v1.15.0) is installed as cp-01. Held until someone releases it');
  await expect(entry.getByRole('link', { name: 'How to go on with talosctl' })).toHaveAttribute('href', 'https://ump.zhurko.de/docs/talos/');
  const ssh = page.getByTestId('inspection-panel');
  await expect(ssh).toContainText('Talos has no SSH. Acquire through rescue… restarts the server and looks at it there.');
  await expect(ssh).not.toContainText('Host key');
  await expect(ssh).not.toContainText('ssh command');

  // The cluster's secrets are in the file, and nowhere in the browser.
  expect(await page.content()).not.toContain(token);
  expect(await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, window.location.href]))).not.toContain(token);
});
