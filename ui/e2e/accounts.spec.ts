// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { expect, test, type Locator } from '@playwright/test';
import { ADMIN_TOKEN, CLOUD_TOKEN } from './env';
import { hostLink, settled, signIn } from './helpers';

const headers = { Authorization: `Bearer ${ADMIN_TOKEN}` };
const RESCUE_BOX = 'Available means: waits in the rescue system, ready for an install';

/**
 * Has the hosts of a new account be Available at once. The fake's servers answer
 * no SSH: meshi need not try to acquire them, and none can wait in the rescue
 * system, which the dialog offers first, with the trust that Hetzner Cloud needs.
 */
async function availableAtOnce(dialog: Locator) {
  const rescue = dialog.getByRole('checkbox', { name: RESCUE_BOX });
  await expect(rescue).toBeChecked();
  await expect(dialog.getByRole('checkbox', { name: "Trust a rescue system's first host key" })).toBeChecked();
  await rescue.uncheck();
  await expect(dialog.getByRole('checkbox', { name: "Trust a rescue system's first host key" })).not.toBeChecked();
  await dialog.getByRole('checkbox', { name: 'Acquire hosts before they are Available' }).uncheck();
}

test('a Hetzner Cloud account is added with a token, synced, and deleted', async ({ page, request }) => {
  await signIn(page, undefined, '/accounts');
  await expect(page.getByRole('heading', { level: 1, name: 'Accounts' })).toBeVisible();
  const name = `e2e-cloud-${Date.now().toString(36)}`;
  const kept = `${name}-51000001`;
  const keptApi = `/api/v1/hosts/default/${kept}`;

  try {
    await page.getByRole('button', { name: 'Add account' }).click();
    const dialog = page.getByRole('dialog');
    await expect(dialog).toBeVisible();
    await dialog.getByRole('radio', { name: /Hetzner Cloud/ }).check();
    await dialog.getByRole('button', { name: 'Next' }).click();

    await expect(dialog.getByRole('heading', { name: 'Add a Hetzner Cloud account' })).toBeVisible();
    // The type's own fields: a token, kept out of sight.
    const token = dialog.getByLabel('API token');
    await expect(token).toHaveAttribute('type', 'password');
    await expect(dialog.getByLabel('Web service login')).toHaveCount(0);

    await dialog.getByRole('textbox', { name: 'Name', exact: true }).fill(name);
    // The dev server's fake Cloud API takes this token, so the account syncs.
    await token.fill(CLOUD_TOKEN);
    await availableAtOnce(dialog);
    await dialog.getByRole('button', { name: 'Add account' }).click();

    await expect(page.getByText('Account added')).toBeVisible();
    await expect(dialog).toBeHidden();
    const card = page.getByRole('region', { name: `Account ${name}` });
    await expect(card).toBeVisible();
    await expect(card).toContainText('Hetzner Cloud');
    await expect(card).toContainText(`${name}-credentials`);
    // Its first sync lists the fake project's servers.
    await expect(card.getByTestId('account-state')).toHaveText('Synced', { timeout: 30_000 });
    await expect(card.getByRole('link', { name: `8 hosts of ${name}` })).toBeVisible();

    // Its servers have the names of cloud-demo's (one fake project, one
    // namespace): the table shows both hosts as web-fsn-1, and their
    // object names, account and server ID, tell them apart.
    await page.goto('/?namespace=default&q=web-fsn-1');
    await settled(page);
    for (const account of ['cloud-demo', name]) {
      await expect(hostLink(page, { namespace: 'default', name: `${account}-51000001` })).toHaveText('web-fsn-1');
    }

    // Archive one of its hosts: it has no owner then, so it outlives the
    // account (neither the garbage collector nor the dev server's stand-in
    // for it deletes it). Its first refresh must be done first.
    await expect
      .poll(async () => (await request.post(`${keptApi}/archive`, { headers, data: { reason: 'e2e: outlives its account' } })).status(), {
        timeout: 30_000,
      })
      .toBe(200);

    await page.goto('/accounts');
    await expect(card).toBeVisible();

    await card.getByRole('button', { name: 'Delete' }).click();
    const confirm = page.getByRole('dialog', { name: `Delete account ${name}?` });
    await expect(confirm.getByTestId('archived-stay')).toHaveText('Its 1 archived host stays in the archive, without an account.');
    await confirm.getByRole('textbox', { name: /to confirm/ }).fill(name);
    await confirm.getByRole('button', { name: 'Delete account' }).click();
    await expect(page.getByText('Account deleted')).toBeVisible();
    await expect(card).toHaveCount(0, { timeout: 30_000 });

    // The account's other hosts go; the archived one stays, without an account.
    await expect
      .poll(async () => ((await (await request.get(`/api/v1/hosts?account=${name}`, { headers })).json()) as { total: number }).total, {
        timeout: 30_000,
      })
      .toBe(0);
    const host = await request.get(keptApi, { headers });
    expect(host.ok()).toBe(true);
    expect(await host.json()).toMatchObject({ phase: 'Archived', accountExists: false, archive: { reason: 'e2e: outlives its account' } });

    // The archive shows the account as deleted, and the host cannot be restored.
    await page.goto('/archive');
    const row = page.getByTestId('archive-row').filter({ hasText: kept });
    await expect(row.getByTestId('account-deleted')).toContainText(name);
    await expect(row.getByTestId('archive-removed')).toContainText('account deleted; last listed');
    await expect(row.getByRole('button', { name: /^Restore/ })).toBeDisabled();
    await row.getByRole('link', { name: 'web-fsn-1' }).click();
    await expect(page.getByTestId('archived-banner')).toContainText('Its account was deleted');
    await expect(page.getByTestId('account-deleted').first()).toContainText(name);
  } finally {
    // The shared dev server goes back to what it had: the account first,
    // so that no sync lists its servers again, then the archived host.
    const account = await request.delete(`/api/v1/accounts/default/${name}`, { headers });
    expect([204, 404]).toContain(account.status());
    const gone = await request.delete(keptApi, { headers });
    expect([204, 404]).toContain(gone.status());
  }
});

// A new account has acquisition on. Without SSH settings meshi logs in to
// nothing: the hosts wait until someone accepts them, or the account's
// acquisition is turned off.
test('the hosts of a new account wait for their acquisition: one is accepted, the rest when it is turned off', async ({ page, request }) => {
  await signIn(page, undefined, '/accounts');
  const name = `e2e-acq-${Date.now().toString(36)}`;
  const api = `/api/v1/accounts/default/${name}`;
  const count = async (query: string) =>
    ((await (await request.get(`/api/v1/hosts?account=${name}&${query}`, { headers })).json()) as { total: number }).total;

  try {
    await page.getByRole('button', { name: 'Add account' }).click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('radio', { name: /Hetzner Cloud/ }).check();
    await dialog.getByRole('button', { name: 'Next' }).click();
    await dialog.getByRole('textbox', { name: 'Name', exact: true }).fill(name);
    await dialog.getByLabel('API token').fill(CLOUD_TOKEN);
    // Without a key its servers cannot wait in the rescue system.
    await expect(dialog.getByRole('checkbox', { name: RESCUE_BOX })).toBeChecked();
    await dialog.getByRole('checkbox', { name: /Inspect hardware over SSH/ }).uncheck();
    await expect(dialog.getByRole('checkbox', { name: RESCUE_BOX })).not.toBeChecked();
    await expect(dialog.getByRole('checkbox', { name: 'Acquire hosts before they are Available' })).toBeChecked();
    await expect(dialog.getByText(/Hosts wait until someone accepts them/)).toBeVisible();
    await dialog.getByRole('button', { name: 'Add account' }).click();
    await expect(page.getByText('Account added')).toBeVisible();
    await expect(dialog).toBeHidden();

    // Its first sync lists the fake project's servers, and all of them wait.
    const card = page.getByRole('region', { name: `Account ${name}` });
    await expect(card.getByTestId('account-state')).toHaveText('Synced', { timeout: 30_000 });
    await expect(card.getByTestId('account-acquisition')).toHaveText('Acquisition: on');
    await expect(card.getByTestId('not-acquired')).toHaveText('8 not acquired', { timeout: 30_000 });
    await card.getByTestId('not-acquired').click();
    await settled(page);
    await expect(page.getByTestId('host-row')).toHaveCount(8);
    await expect(page.getByTestId('phase-words').filter({ hasText: 'look at it first' })).toHaveCount(8, { timeout: 30_000 });
    await expect.poll(() => count('phase=Available'), { timeout: 30_000 }).toBe(0);

    // One is accepted, with a note.
    const host = `${name}-51000001`;
    await hostLink(page, { namespace: 'default', name: host }).click();
    const panel = page.getByTestId('acquisition-panel');
    await expect(panel.getByTestId('acquisition-message')).toContainText('the account has no SSH settings');
    await expect(panel.getByRole('button', { name: 'Acquire' })).toHaveCount(0);
    // Its first refresh may still run: the buttons are off then.
    await panel.getByRole('button', { name: 'Accept…' }).click({ timeout: 30_000 });
    const accept = page.getByRole('dialog', { name: /^Accept / });
    await accept.getByRole('button', { name: 'Accept' }).click();
    await expect(accept.getByText('say why the host is accepted')).toBeVisible();
    await accept.getByRole('textbox', { name: 'Note' }).fill('e2e: good enough');
    await accept.getByRole('button', { name: 'Accept' }).click();
    await expect(accept).toBeHidden();
    await expect(page.getByTestId('phase-badge')).toHaveText('Available', { timeout: 30_000 });
    await expect(panel.getByTestId('acquisition-state')).toHaveText('accepted');
    await expect(panel.getByTestId('acquisition-override')).toContainText('e2e: good enough');
    await expect(page.getByTestId('history-entry').filter({ hasText: 'accepted: e2e: good enough' })).toHaveCount(1, { timeout: 30_000 });
    expect(await count('acquisition=waiting')).toBe(7);

    // Turned off, the others become Available; the record of the accept stays.
    await page.goto('/accounts');
    await card.getByRole('button', { name: 'Edit' }).click();
    const edit = page.getByRole('dialog', { name: `Edit ${name}` });
    await edit.getByRole('checkbox', { name: 'Acquire hosts before they are Available' }).uncheck();
    await expect(edit.getByText(/the hosts that wait become Available/)).toBeVisible();
    await edit.getByRole('button', { name: 'Save' }).click();
    await expect(edit).toBeHidden();
    await expect.poll(() => count('phase=Available'), { timeout: 30_000 }).toBe(8);
    await expect(card.getByTestId('not-acquired')).toHaveCount(0, { timeout: 30_000 });
    const detail = (await (await request.get(`/api/v1/hosts/default/${host}`, { headers })).json()) as object;
    expect(detail).toMatchObject({ acquisition: { state: 'notRequired' }, acquisitionRecord: { override: { note: 'e2e: good enough' } } });
  } finally {
    const account = await request.delete(api, { headers });
    expect([204, 404]).toContain(account.status());
    // Its hosts go with it: the next tests count the seeded ones.
    await expect.poll(() => count(''), { timeout: 30_000 }).toBe(0);
  }
});

// A password is a second way to log in over SSH. The servers of the fake
// that this account talks to do not answer SSH, so this checks the dialogs
// and the API, not a login: the account is paused, so no sync lists servers
// and nothing is inspected.
test('an account gets an SSH password: write-only, "set" once saved, replaced and removed', async ({ page, request }) => {
  await signIn(page, undefined, '/accounts');
  const stamp = Date.now().toString(36);
  const name = `e2e-pw-${stamp}`;
  const password = `e2e-ssh-password-${stamp}`;
  const api = `/api/v1/accounts/default/${name}`;
  const noPassword = async () => {
    const answer = await request.get(api, { headers });
    expect(answer.ok()).toBe(true);
    const text = await answer.text();
    expect(text).not.toContain(password);
    expect(await page.content()).not.toContain(password);
    return JSON.parse(text) as { inspection: Record<string, unknown> | null };
  };

  try {
    await page.getByRole('button', { name: 'Add account' }).click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('radio', { name: /Hetzner Cloud/ }).check();
    await dialog.getByRole('button', { name: 'Next' }).click();
    await dialog.getByRole('textbox', { name: 'Name', exact: true }).fill(name);
    await dialog.getByLabel('API token').fill(CLOUD_TOKEN);
    await dialog.getByRole('checkbox', { name: /Start paused/ }).check();
    await expect(dialog.getByRole('checkbox', { name: /Inspect hardware over SSH/ })).toBeChecked();
    await dialog.getByRole('radio', { name: 'No key (password only)' }).check();

    // Neither a key nor a password: refused before anything is sent.
    await dialog.getByRole('button', { name: 'Add account' }).click();
    await expect(dialog.getByText(/give a key, a password or both/)).toBeVisible();

    const field = dialog.getByLabel('SSH password', { exact: true });
    await expect(field).toHaveAttribute('type', 'password');
    await field.fill(password);
    // The opt-in is off, with its warning.
    const optIn = dialog.getByRole('checkbox', { name: /Send the password to a new host key/ });
    await expect(optIn).not.toBeChecked();
    await expect(dialog.getByText(/at that first connection gets the password/)).toBeVisible();
    await optIn.check();
    await dialog.getByRole('button', { name: 'Add account' }).click();
    await expect(page.getByText('Account added')).toBeVisible();
    await expect(dialog).toBeHidden();
    const card = page.getByRole('region', { name: `Account ${name}` });
    await expect(card).toContainText('root, port 22, password');
    expect((await noPassword()).inspection).toMatchObject({ sshKeySecret: '', passwordSet: true, passwordToNewHostKey: true });

    // Editing: "set", nothing to read back, kept unless asked.
    await card.getByRole('button', { name: 'Edit' }).click();
    let edit = page.getByRole('dialog', { name: `Edit ${name}` });
    await expect(edit.getByTestId('inspection-now')).toContainText('with a password, the password also to new host keys');
    await edit.getByRole('radio', { name: 'Change' }).check();
    await expect(edit.getByTestId('password-set')).toHaveText('set');
    await expect(edit.getByRole('radio', { name: 'Keep the password' })).toBeChecked();
    await expect(edit.getByLabel(/SSH password/)).toHaveCount(0);
    await edit.getByRole('radio', { name: 'Replace it' }).check();
    await edit.getByLabel('New SSH password').fill(`${password}-2`);
    // The opt-in shows as saved; turned off, a new server gets no password.
    const optInAgain = edit.getByRole('checkbox', { name: /Send the password to a new host key/ });
    await expect(optInAgain).toBeChecked();
    await optInAgain.uncheck();
    await edit.getByRole('button', { name: 'Save' }).click();
    await expect(page.getByText('Account saved')).toBeVisible();
    await expect(edit).toBeHidden();
    expect((await noPassword()).inspection).toMatchObject({ passwordSet: true, passwordToNewHostKey: false });

    // Removing the only way to log in is refused; removing inspection is not.
    await card.getByRole('button', { name: 'Edit' }).click();
    edit = page.getByRole('dialog', { name: `Edit ${name}` });
    await edit.getByRole('radio', { name: 'Change' }).check();
    await edit.getByRole('radio', { name: 'Remove it' }).check();
    await edit.getByRole('button', { name: 'Save' }).click();
    await expect(edit.getByText(/give a key, a password or both/)).toBeVisible();
    await edit.getByRole('radio', { name: 'Remove', exact: true }).check();
    await expect(edit.getByText(/the key and password Secrets meshi made for the account are deleted/)).toBeVisible();
    await edit.getByRole('button', { name: 'Save' }).click();
    await expect(edit).toBeHidden();
    await expect(card).toContainText('SSH inspection: off');
    expect((await noPassword()).inspection).toBeNull();
  } finally {
    const account = await request.delete(api, { headers });
    expect([204, 404]).toContain(account.status());
  }
});

// A key meshi makes: on by default in the add dialog. The account is
// paused, so no sync lists servers and nothing is inspected; the test
// checks the public half the card and the API show, and that a new key
// changes it. The private half is never in an answer or on the page.
test('an account gets a key meshi makes: its public half on the card, a new key changes it', async ({ page, request }) => {
  await signIn(page, undefined, '/accounts');
  const name = `e2e-key-${Date.now().toString(36)}`;
  const api = `/api/v1/accounts/default/${name}`;
  const answer = async () => {
    const res = await request.get(api, { headers });
    expect(res.ok()).toBe(true);
    const text = await res.text();
    expect(text).not.toContain('PRIVATE KEY');
    return JSON.parse(text) as { ssh: { publicKey: string; fingerprintSHA256: string; generated: boolean } | null };
  };

  try {
    await page.getByRole('button', { name: 'Add account' }).click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('radio', { name: /Hetzner Cloud/ }).check();
    await dialog.getByRole('button', { name: 'Next' }).click();
    await dialog.getByRole('textbox', { name: 'Name', exact: true }).fill(name);
    await dialog.getByLabel('API token').fill(CLOUD_TOKEN);
    await dialog.getByRole('checkbox', { name: /Start paused/ }).check();
    // SSH on, not automatic, with a key meshi makes.
    await expect(dialog.getByRole('checkbox', { name: /Inspect hardware over SSH/ })).toBeChecked();
    await expect(dialog.getByRole('checkbox', { name: /Inspect automatically/ })).not.toBeChecked();
    await expect(dialog.getByRole('radio', { name: 'meshi makes a key' })).toBeChecked();
    await dialog.getByRole('button', { name: 'Add account' }).click();
    await expect(page.getByText('Account added')).toBeVisible();
    await expect(dialog).toBeHidden();

    const card = page.getByRole('region', { name: `Account ${name}` });
    await expect(card).toContainText('root, port 22, key');
    const key = card.getByRole('group', { name: 'SSH key' });
    const publicKey = key.getByTestId('ssh-public-key');
    await expect(publicKey).toHaveText(new RegExp(`^ssh-ed25519 AAAA\\S+ meshi:default/${name}$`));
    const sha256 = key.getByTestId('ssh-fingerprint-sha256');
    await expect(sha256).toHaveText(/^SHA256:[A-Za-z0-9+/]{43}$/);
    await expect(key.getByTestId('ssh-fingerprint-md5')).toHaveText(/^([0-9a-f]{2}:){15}[0-9a-f]{2}$/);
    await expect(key.getByText('made by meshi')).toBeVisible();
    await expect(key.getByRole('button', { name: 'Copy the public key' })).toBeVisible();
    const first = (await sha256.textContent()) ?? '';
    // The API shows the same key, once the account controller has read it too.
    await expect.poll(async () => (await answer()).ssh?.fingerprintSHA256, { timeout: 30_000 }).toBe(first);
    expect((await answer()).ssh).toMatchObject({ publicKey: await publicKey.textContent(), generated: true });

    // A new key, after a confirmation that says what it does to servers.
    await key.getByRole('button', { name: 'New key…' }).click();
    const confirm = page.getByRole('dialog', { name: `New SSH key for ${name}?` });
    await expect(confirm).toContainText('meshi removes nothing from them');
    await confirm.getByRole('button', { name: 'Make a new key' }).click();
    await expect(page.getByText('New SSH key made')).toBeVisible();
    await expect(confirm).toBeHidden();
    // The API never shows the old key again: null (reading the key…)
    // until the account controller has read the new one.
    const seen: (string | null)[] = [];
    await expect
      .poll(
        async () => {
          const fp = (await answer()).ssh?.fingerprintSHA256 ?? null;
          seen.push(fp);
          return fp !== null && fp !== first;
        },
        { timeout: 30_000 },
      )
      .toBe(true);
    expect(seen).not.toContain(first);
    const second = seen[seen.length - 1] ?? '';
    await expect(sha256).toHaveText(second, { timeout: 30_000 });
    expect(second).toMatch(/^SHA256:/);
    expect(await page.content()).not.toContain('PRIVATE KEY');
  } finally {
    // The key's Secret belongs to the account and goes with it.
    const account = await request.delete(api, { headers });
    expect([204, 404]).toContain(account.status());
  }
});

// The key of a new account is at the ISP as soon as its first sync went
// through, so that somebody can choose it for the next server. The dev
// server's fake Cloud project keeps the keys.
test("a new account's key is at the ISP by the name on the card, and so is a new key", async ({ page, request }) => {
  await signIn(page, undefined, '/accounts');
  const name = `e2e-isp-${Date.now().toString(36)}`;
  const api = `/api/v1/accounts/default/${name}`;
  const card = page.getByRole('region', { name: `Account ${name}` });
  const atISP = card.getByTestId('ssh-key-at-isp');
  const md5 = card.getByTestId('ssh-fingerprint-md5');
  /** The name meshi gives a key: it ends with the first 8 digits of the fingerprint. */
  const keyName = (fingerprint: string) => `meshi-default-${name}-${fingerprint.replaceAll(':', '').slice(0, 8)}`;

  try {
    await page.getByRole('button', { name: 'Add account' }).click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('radio', { name: /Hetzner Cloud/ }).check();
    await dialog.getByRole('button', { name: 'Next' }).click();
    await dialog.getByRole('textbox', { name: 'Name', exact: true }).fill(name);
    await dialog.getByLabel('API token').fill(CLOUD_TOKEN);
    await expect(dialog.getByRole('checkbox', { name: 'Register the key at Hetzner Cloud' })).toBeChecked();
    await availableAtOnce(dialog);
    await dialog.getByRole('button', { name: 'Add account' }).click();
    await expect(dialog).toBeHidden();

    await expect(atISP).toContainText('At Hetzner Cloud as ', { timeout: 30_000 });
    const firstMD5 = (await md5.textContent()) ?? '';
    expect(firstMD5).toMatch(/^([0-9a-f]{2}:){15}[0-9a-f]{2}$/);
    const first = keyName(firstMD5);
    await expect(atISP).toContainText(`At Hetzner Cloud as ${first} `);
    await expect(atISP.getByRole('button', { name: "Copy the key's name" })).toBeVisible();
    await expect(atISP).toContainText('Acquisition is off for this account');
    await atISP.getByRole('button', { name: 'Edit account' }).click();
    const edit = page.getByRole('dialog', { name: `Edit ${name}` });
    await expect(edit.getByTestId('ssh-key-at-isp')).toContainText(first);
    await edit.getByRole('button', { name: 'Cancel' }).click();

    // A new key: the question names the old one, and a sync that starts at
    // once registers the new one, long before the next is due.
    await card.getByRole('button', { name: 'New key…' }).click();
    const confirm = page.getByRole('dialog', { name: `New SSH key for ${name}?` });
    await expect(confirm.getByTestId('old-key-stays')).toContainText(`The old key stays at Hetzner Cloud as ${first}.`);
    await confirm.getByRole('button', { name: 'Make a new key' }).click();
    await expect(confirm).toBeHidden();
    await expect(md5).not.toHaveText(firstMD5);
    const second = keyName((await md5.textContent()) ?? '');
    await expect(atISP).toContainText(`At Hetzner Cloud as ${second} `, { timeout: 30_000 });

    // Both stay there when the account goes, and the question says so.
    await card.getByRole('button', { name: 'Delete' }).click();
    const gone = page.getByRole('dialog', { name: `Delete account ${name}?` });
    await expect(gone.getByTestId('keys-stay')).toContainText(`stay there: ${first}, ${second}.`);
    await gone.getByRole('button', { name: 'Cancel' }).click();
  } finally {
    const account = await request.delete(api, { headers });
    expect([204, 404]).toContain(account.status());
    // Its hosts go with it: the next tests count the seeded ones.
    await expect
      .poll(async () => ((await (await request.get(`/api/v1/hosts?account=${name}`, { headers })).json()) as { total: number }).total, {
        timeout: 30_000,
      })
      .toBe(0);
  }
});

// An account from before an update, or from git, has the registration off:
// nothing goes to the ISP until somebody presses the button on its card.
test('the button on the card has meshi register the key of an account that did not ask for it', async ({ page, request }) => {
  const name = `e2e-reg-${Date.now().toString(36)}`;
  const api = `/api/v1/accounts/default/${name}`;
  const made = await request.post('/api/v1/accounts', {
    headers,
    data: {
      namespace: 'default',
      name,
      type: 'hetzner-cloud',
      credentials: { token: CLOUD_TOKEN },
      inspection: { user: 'admin', port: 2222, registerKey: false },
      acquisition: { enabled: false },
    },
  });
  expect(made.status()).toBe(201);
  try {
    await signIn(page, undefined, '/accounts');
    const card = page.getByRole('region', { name: `Account ${name}` });
    const atISP = card.getByTestId('ssh-key-at-isp');
    await expect(card.getByTestId('account-state')).toHaveText('Synced', { timeout: 30_000 });
    await expect(atISP).toContainText('meshi does not register the key at Hetzner Cloud by itself.');
    expect(await (await request.get(api, { headers })).json()).toMatchObject({ inspection: { registerKey: false }, ssh: { atISP: null }, keysAtISP: [] });

    await atISP.getByRole('button', { name: 'Register it at Hetzner Cloud' }).click();
    await expect(atISP).toContainText(`At Hetzner Cloud as meshi-default-${name}-`, { timeout: 30_000 });
    await expect(atISP).toContainText('This account logs in as admin, port 2222');
    // The other settings stay as they were.
    expect(await (await request.get(api, { headers })).json()).toMatchObject({
      inspection: { user: 'admin', port: 2222, auto: false, passwordToNewHostKey: false, registerKey: true },
    });
  } finally {
    const account = await request.delete(api, { headers });
    expect([204, 404]).toContain(account.status());
    await expect
      .poll(async () => ((await (await request.get(`/api/v1/hosts?account=${name}`, { headers })).json()) as { total: number }).total, {
        timeout: 30_000,
      })
      .toBe(0);
  }
});

// Hetzner Cloud reports no host key for its rescue system, so an account
// with a key alone keeps a host's rescue system shut until somebody turns
// the checkbox on. Nothing is asked of a server here: the fake's servers
// answer no SSH.
test("a host whose rescue system is not trusted leads to the checkbox in its account's settings", async ({ page, request }) => {
  const name = `e2e-trust-${Date.now().toString(36)}`;
  const api = `/api/v1/accounts/default/${name}`;
  const host = `${name}-51000001`;
  const label = "Trust a rescue system's first host key";
  const menu = page.getByRole('menu', { name: 'More actions' });
  const rescue = menu.getByRole('menuitem', { name: /^Acquire through rescue…/ });
  const install = menu.getByRole('menuitem', { name: /^Install OS…/ });
  const link = menu.getByRole('menuitem', { name: "Open the account's settings…" });

  const made = await request.post('/api/v1/accounts', {
    headers,
    data: {
      namespace: 'default',
      name,
      type: 'hetzner-cloud',
      credentials: { token: CLOUD_TOKEN },
      // A key meshi makes, and nothing that logs in by itself.
      inspection: {},
      acquisition: { enabled: false },
    },
  });
  expect(made.status()).toBe(201);
  try {
    await expect
      .poll(
        async () => {
          const res = await request.get(`/api/v1/hosts/default/${host}`, { headers });
          return res.ok() && ((await res.json()) as { detailsUpdated: string | null }).detailsUpdated !== null;
        },
        { timeout: 30_000 },
      )
      .toBe(true);
    await signIn(page, undefined, `/hosts/default/${host}`);
    await page.getByTestId('danger-menu').click({ timeout: 30_000 });
    for (const item of [rescue, install]) {
      await expect(item).toBeDisabled();
      await expect(item).toContainText(`turn on "${label}" in the account's settings`);
    }
    await link.click();

    // The dialog of that account, with the focus on the checkbox, in view and off.
    const edit = page.getByRole('dialog', { name: `Edit ${name}` });
    await expect(edit).toBeVisible();
    await expect(page).toHaveURL((u) => u.pathname === '/accounts' && u.searchParams.get('edit') === `default/${name}`);
    const box = edit.getByRole('checkbox', { name: label });
    await expect(box).toBeFocused();
    await expect(box).toBeInViewport();
    await expect(box).not.toBeChecked();
    // The warning beside it can be read to its end.
    await expect(edit.getByText(/someone in between at that connection can pass for the server/)).toBeInViewport({ ratio: 1 });
    // Nothing of the SSH settings is about to change with it.
    await expect(edit.getByRole('region', { name: 'SSH inspection' }).getByRole('radio', { name: 'Keep' })).toBeChecked();
    await box.check();
    await edit.getByRole('button', { name: 'Save' }).click();
    await expect(page.getByText('Account saved')).toBeVisible();
    await expect(edit).toBeHidden();
    await expect(page).toHaveURL((u) => u.pathname === '/accounts' && u.search === '');

    // Going back leads to the host, whose items are on now.
    await page.goBack();
    await expect(page).toHaveURL((u) => u.pathname === `/hosts/default/${host}`);
    await page.getByTestId('danger-menu').click({ timeout: 30_000 });
    await expect(rescue).toBeEnabled();
    await expect(install).toBeEnabled();
    await expect(link).toHaveCount(0);
  } finally {
    const account = await request.delete(api, { headers });
    expect([204, 404]).toContain(account.status());
    // Its hosts go with it: the next tests count the seeded ones.
    await expect
      .poll(async () => ((await (await request.get(`/api/v1/hosts?account=${name}`, { headers })).json()) as { total: number }).total, {
        timeout: 30_000,
      })
      .toBe(0);
  }
});
