// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { type APIRequestContext, type BrowserContext, type Page } from '@playwright/test';
import { CSRF, aliceOf, auditSince, currentSession, expect, freshContext, pageHeader, providerSignIn, test, uniqueName } from './auth';
import { AUTH_URL, IDLE_URL } from './env';
import { signInAs, PHONE } from './helpers';
import { codeAt, freshCode, stepAt } from './totp';

const obs = (...a: unknown[]) => console.log('OBS', ...a.map((x) => (typeof x === 'string' ? x : JSON.stringify(x))));
const shot = async (page: Page, name: string) => page.screenshot({ path: `test-results/shots/${name}.png`, animations: 'disabled' });
const codeDialog = (page: Page) => page.getByRole('dialog', { name: 'Enter a code from your app' });
const signInDialog = (page: Page) => page.getByRole('dialog', { name: 'Sign in again' });
const active = (page: Page) =>
  page.evaluate(() => {
    const e = document.activeElement as HTMLElement | null;
    const d = e?.closest('dialog');
    return `${e?.tagName} "${(e?.getAttribute('aria-label') ?? (e as HTMLInputElement)?.labels?.[0]?.textContent ?? e?.textContent ?? '').slice(0, 40)}" in "${d?.querySelector('h2')?.textContent ?? 'the page'}"`;
  });
const text = async (page: Page) => (await page.evaluate(() => (document.querySelector('dialog:last-of-type') ?? document.body).textContent ?? '')).replace(/\s+/g, ' ');
const tabTo = async (page: Page, re: RegExp, max = 60) => {
  for (let i = 0; i < max; i++) {
    if (re.test(await active(page))) return i;
    await page.keyboard.press('Tab');
  }
  throw new Error(`no ${re} with Tab; at ${await active(page)}`);
};
const looks = async (page: Page, name: string) => {
  for (const [w, size] of [['1280', { width: 1280, height: 800 }], ['390', PHONE]] as const) {
    for (const colorScheme of ['light', 'dark'] as const) {
      await page.setViewportSize(size);
      await page.emulateMedia({ colorScheme });
      await shot(page, `${name}-${w}-${colorScheme}`);
    }
  }
  const wide = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth);
  if (wide) obs(name, 'scrolls sideways at 390');
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.emulateMedia({ colorScheme: 'light' });
};
const post = (r: APIRequestContext, path: string, data: unknown) => r.post(`${AUTH_URL}/api/v1${path}`, { headers: CSRF, data: data as Record<string, unknown> });
async function makeUserAdmin(admin: APIRequestContext, page: Page, binding: string): Promise<void> {
  const user = (await currentSession(page, AUTH_URL))!.principal.replace(/^user:/, '');
  obs('the provider user is', user);
  const r = await post(admin, '/rolebindings', { name: binding, role: 'user-admin', namespaces: ['*'], subjects: [{ kind: 'User', name: user }] });
  expect([201, 409]).toContain(r.status());
  await expect(async () => {
    await page.reload();
    await expect(page.getByRole('link', { name: 'Administration' })).toBeVisible({ timeout: 3_000 });
  }).toPass();
}
async function newUser(page: Page, name: string) {
  await page.goto('/admin/users');
  await page.getByRole('button', { name: 'New local user' }).click();
  const form = page.getByRole('dialog', { name: 'New local user' });
  await form.getByLabel('User name').fill(name);
  await form.getByRole('button', { name: 'Create user' }).click();
  return form;
}
const created = (page: Page, name: string) => page.getByRole('dialog', { name: `User ${name} created` });

test.beforeEach(() => test.setTimeout(240_000));

test('K keyboard alone', async ({ browser }) => {
  const context = await freshContext(browser);
  const page = await context.newPage();
  const alice = aliceOf('webkit');
  await signInAs(page, alice, '/admin/users');
  await page.reload();
  await expect(page.getByRole('button', { name: 'New local user' })).toBeVisible();
  obs('K tabs to the button', await tabTo(page, /New local user/));
  await page.keyboard.press('Enter');
  const name = uniqueName('kb', 'x');
  await page.keyboard.type(name);
  await page.keyboard.press('Enter');
  await expect(codeDialog(page)).toBeVisible();
  obs('K focus when the question opens:', await active(page));
  await looks(page, 'K1-question');
  obs('K text:', await text(page));
  // nothing typed
  await page.keyboard.press('Enter');
  obs('K empty:', await codeDialog(page).getByRole('alert').textContent());
  await shot(page, 'K2-empty');
  // the code of the sign-in: the current step at the sign-in
  await page.keyboard.type('12345');
  await page.keyboard.press('Enter');
  obs('K five digits:', await codeDialog(page).getByRole('alert').textContent());
  await page.keyboard.press('Control+A');
  await page.keyboard.type(codeAt(alice.secret!, stepAt(Date.now()) - 100));
  await page.keyboard.press('Enter');
  await expect(codeDialog(page).getByRole('alert')).toContainText('not accepted');
  obs('K wrong, Enter in the field:', await codeDialog(page).getByRole('alert').textContent(), await active(page));
  await looks(page, 'K3-wrong');
  await page.waitForTimeout(1200);
  await page.keyboard.type(codeAt(alice.secret!, stepAt(Date.now()) - 101));
  await tabTo(page, /Continue/);
  await page.keyboard.press('Enter');
  await page.waitForTimeout(1500);
  obs('K wrong, Enter on Continue:', await active(page));
  // where does Tab go
  const order: string[] = [];
  for (let i = 0; i < 6; i++) {
    await page.keyboard.press('Tab');
    order.push(await active(page));
  }
  obs('K tab order', order);
  await tabTo(page, /INPUT "Code/);
  // right after a wrong one, at once
  await page.keyboard.press('Control+A');
  await page.keyboard.type(codeAt(alice.secret!, stepAt(Date.now()) - 102));
  await page.keyboard.press('Enter');
  await page.waitForTimeout(400);
  await page.keyboard.type(codeAt(alice.secret!, stepAt(Date.now()) - 103));
  await page.keyboard.press('Enter');
  await page.waitForTimeout(700);
  obs('K two within a second:', await codeDialog(page).getByRole('alert').textContent());
  await page.keyboard.press('Escape');
  await expect(codeDialog(page)).toHaveCount(0);
  obs('K after Escape: form open', await page.getByRole('dialog', { name: 'New local user' }).isVisible(), await active(page));
  await looks(page, 'K4-cancelled');
  await tabTo(page, /Create user/);
  await page.keyboard.press('Enter');
  await expect(codeDialog(page)).toBeVisible();
  await page.waitForTimeout(1200);
  await page.keyboard.type(await freshCode(AUTH_URL, alice.secret!));
  await page.keyboard.press('Enter');
  await expect(created(page, name)).toBeVisible();
  obs('K done, focus:', await active(page));
  await context.close();
});

test('T two tabs, a reload', async ({ browser }) => {
  const context = await freshContext(browser);
  const a = await context.newPage();
  const alice = aliceOf('webkit');
  await signInAs(a, alice, '/admin/users');
  const b = await context.newPage();
  await b.goto('/admin/users');
  await expect(b.getByRole('button', { name: 'New local user' })).toBeVisible();
  await b.waitForTimeout(1000);
  await a.reload();
  await expect(a.getByRole('button', { name: 'New local user' })).toBeVisible();
  const n = uniqueName('tab', 'x');
  await newUser(a, n);
  await a.waitForTimeout(1500);
  obs('T signed in in A, B opened after it, A loaded anew while B is open; A is asked:', await codeDialog(a).isVisible(), 'created:', await created(a, n).isVisible());
  await context.close();
  // B opened, A closed.
  const c2 = await freshContext(browser);
  const p = await c2.newPage();
  await signInAs(p, alice, '/admin/users');
  const q = await c2.newPage();
  await q.goto('/admin/users');
  await expect(q.getByRole('button', { name: 'New local user' })).toBeVisible();
  await q.waitForTimeout(1000);
  await p.close();
  await newUser(q, `${n}-2`);
  await q.waitForTimeout(1500);
  obs('T signed in in A, B opened, A closed; B is asked:', await codeDialog(q).isVisible());
  await c2.close();
});

test('U the code of the sign-in, and a locked account', async ({ browser }) => {
  const context = await freshContext(browser);
  const page = await context.newPage();
  const alice = aliceOf('firefox');
  let used = '';
  page.on('request', (r) => {
    if (r.url().endsWith('/login/mfa')) used = (r.postDataJSON() as { code: string }).code;
  });
  await signInAs(page, alice, '/admin/users');
  await page.reload();
  const name = uniqueName('used', 'x');
  const form = await newUser(page, name);
  await codeDialog(page).getByLabel('Code', { exact: true }).fill(used);
  await page.keyboard.press('Enter');
  await expect(codeDialog(page).getByRole('alert')).toBeVisible();
  obs('U used:', await codeDialog(page).getByRole('alert').textContent());
  await looks(page, 'U1-used');
  // a recovery code
  await codeDialog(page).getByLabel('Code', { exact: true }).fill('3-7KQ2M-9TX4H-PDZ8W');
  await page.keyboard.press('Enter');
  obs('U recovery code:', await codeDialog(page).getByRole('alert').textContent());
  // Somebody types wrong passwords for alice.
  const other = await freshContext(browser);
  let states: number[] = [];
  for (let i = 0; i < 12; i++) {
    const r = await post(other.request, '/auth/login/password', { username: alice.name, password: 'Wrong-orchard-2026' });
    if (r.status() === 200) {
      const v = r.headers()['x-meshi-page'];
      const m = await other.request.post(`${AUTH_URL}/api/v1/auth/login/mfa`, { headers: { ...CSRF, ...(v ? { 'X-Meshi-Page': v } : {}) }, data: { code: '000000' } });
      states.push(m.status());
    } else states.push(r.status());
    await page.waitForTimeout(1100);
  }
  obs('U answers', states);
  await codeDialog(page).getByLabel('Code', { exact: true }).fill(await freshCode(AUTH_URL, alice.secret!));
  await page.keyboard.press('Enter');
  await page.waitForTimeout(1500);
  obs('U locked, a right code:', await codeDialog(page).getByRole('alert').textContent());
  await looks(page, 'U2-locked');
  await codeDialog(page).getByRole('button', { name: 'Cancel' }).click();
  await form.getByRole('button', { name: 'Cancel' }).click();
  await page.goto('/admin/users');
  const row = page.getByRole('row', { name: `User ${alice.name}`, exact: true });
  await expect(row).toBeVisible();
  obs('U the row:', (await row.textContent())!.replace(/\s+/g, ' '));
  await row.getByRole('button', { name: /Actions for/ }).click();
  obs('U the own menu:', await page.getByRole('menuitem').allTextContents());
  await shot(page, 'U3-own-menu');
  await page.getByRole('menuitem', { name: 'Unlock…' }).click();
  const unlock = page.getByRole('dialog', { name: `Unlock ${alice.name}?` });
  await unlock.getByLabel(/Reason/).fill('me again');
  await unlock.getByRole('button', { name: 'Unlock' }).click();
  await page.waitForTimeout(1500);
  obs('U unlocked oneself, asked for a code:', await codeDialog(page).isVisible(), 'row:', (await row.textContent())!.replace(/\s+/g, ' '));
  await newUser(page, `${name}-2`);
  await codeDialog(page).getByLabel('Code', { exact: true }).fill(await freshCode(AUTH_URL, alice.secret!));
  await page.keyboard.press('Enter');
  await expect(created(page, `${name}-2`)).toBeVisible();
  obs('U then a code counts');
  await context.close();
  await other.close();
});

test('B much typed in a binding; the session ends meanwhile; the update', async ({ browser, adminPage }) => {
  const context = await freshContext(browser);
  const page = await context.newPage();
  const alice = aliceOf('webkit');
  await signInAs(page, alice, '/admin/role-bindings');
  await page.reload();
  await page.getByRole('button', { name: 'New binding' }).click();
  const dialog = page.getByRole('dialog', { name: 'New role binding' });
  const bname = uniqueName('much', 'x');
  await dialog.getByLabel('Name', { exact: true }).fill(bname);
  await dialog.getByRole('combobox', { name: 'Role' }).selectOption('operator');
  await dialog.getByRole('radio', { name: 'These namespaces' }).check();
  await dialog.getByLabel('Namespace names').fill('default, team-b, team-c');
  await dialog.getByLabel('Subject 1 name').fill('olivia');
  await dialog.getByRole('button', { name: 'Add subject' }).click();
  await dialog.getByLabel('Subject 2 name').fill('bob');
  await dialog.getByLabel('Description').fill('On call in winter: ticket OPS-1234, asked for by the team lead, until spring.');
  await dialog.getByLabel('Expires on').fill('2099-03-31');
  await dialog.getByRole('button', { name: 'Create binding' }).click();
  await expect(codeDialog(page)).toBeVisible();
  obs('B text:', await text(page));
  await looks(page, 'B1-binding');
  // An old replica answers.
  await page.route('**/api/v1/session/factor', (r) => r.fulfill({ status: 404, json: { error: { code: 'not_found', message: 'no such endpoint' } } }), { times: 1 });
  await codeDialog(page).getByLabel('Code', { exact: true }).fill('123456');
  await page.keyboard.press('Enter');
  await expect(codeDialog(page).getByRole('alert')).toBeVisible();
  obs('B an older meshi:', await codeDialog(page).getByRole('alert').textContent());
  await codeDialog(page).getByRole('button', { name: 'Cancel' }).click();
  obs('B kept:', await dialog.getByLabel('Description').inputValue(), await dialog.getByLabel('Subject 2 name').inputValue(), await dialog.getByLabel('Expires on').inputValue());
  await looks(page, 'B2-cancelled');
  await dialog.getByRole('button', { name: 'Create binding' }).click();
  await expect(codeDialog(page)).toBeVisible();
  // The session ends.
  const me = (await currentSession(page, AUTH_URL))!.name;
  const end = await adminPage.request.delete(`${AUTH_URL}/api/v1/sessions/${me}`, { headers: CSRF });
  obs('B the session was ended:', end.status());
  await page.waitForTimeout(3000);
  obs('B at once: question open', await codeDialog(page).isVisible(), 'login', await page.getByRole('heading', { name: 'Sign in to meshi' }).isVisible());
  if (await codeDialog(page).isVisible()) {
    await codeDialog(page).getByLabel('Code', { exact: true }).fill(await freshCode(AUTH_URL, alice.secret!));
    await page.keyboard.press('Enter');
    await page.waitForTimeout(2000);
  }
  await shot(page, 'B3-ended');
  obs('B after it:', await text(page));
  await context.close();
});

test('W what each change is called', async ({ browser, adminPage }) => {
  const context = await freshContext(browser);
  const page = await context.newPage();
  await signInAs(page, aliceOf('webkit'), '/admin/users');
  await page.reload();
  const name = uniqueName('what', 'x');
  expect((await post(adminPage.request, '/users', { name })).status()).toBe(201);
  const since = Date.now();
  const ask = async (item: string, confirm: string, box: RegExp) => {
    await page.goto('/admin/users');
    const row = page.getByRole('row', { name: `User ${name}`, exact: true });
    await row.getByRole('button', { name: /Actions for/ }).click();
    await page.getByRole('menuitem', { name: item }).click();
    const d = page.getByRole('dialog', { name: box });
    await d.getByLabel(/Reason/).fill('ticket OPS-77');
    await d.getByRole('button', { name: confirm, exact: true }).click();
    await page.waitForTimeout(1200);
    const asked = await codeDialog(page).isVisible();
    obs('W', item, 'asked:', asked, asked ? (await text(page)).slice(0, 220) : '');
    if (asked) {
      await shot(page, `W-${confirm.replace(/\W+/g, '-')}`);
      await codeDialog(page).getByRole('button', { name: 'Cancel' }).click();
      obs('W reason kept:', await d.getByLabel(/Reason/).inputValue(), '|', await d.getByRole('alert').allTextContents());
      await d.getByRole('button', { name: 'Cancel' }).click();
    }
  };
  await ask('Reset password…', 'Reset password', /Reset the password/);
  await ask('Disable…', 'Disable', /Disable/);
  await ask('Enable…', 'Enable', /Enable/);
  await ask('Sign out everywhere…', 'Sign out', /Sign/);
  obs('W events', auditSince(since).filter((e) => e.event === 'access.denied').map((e) => `${e.actor.name} ${e.reason} ${JSON.stringify(e.details)}`));
  await context.close();
});

test('P a provider: the ways that go wrong', async ({ adminPage, browser }) => {
  const context: BrowserContext = await freshContext(browser);
  const page = await context.newPage();
  await page.goto('/');
  await providerSignIn(page, 'Keycloak (fake)', 'alice');
  await expect(page.getByTestId('user-menu')).toBeVisible();
  await makeUserAdmin(adminPage.request, page, uniqueName('kc-ua', 'x'));
  const block = () =>
    page.route('**/api/v1/session/factor', (r) =>
      r.fulfill({ status: 403, json: { error: { code: 'second_factor_unavailable', reason: 'sign_in', message: 'Your sign-in is more than a minute ago.' } } }),
    );
  await block();
  const name = uniqueName('kc', 'x');
  const form = await newUser(page, name);
  await expect(signInDialog(page)).toBeVisible();
  obs('P focus:', await active(page));
  obs('P text:', await text(page));
  await looks(page, 'P1-signin');
  const go = async (who: string) => {
    const opened = context.waitForEvent('page');
    await signInDialog(page).getByRole('link').click();
    const tab = await opened;
    await tab.getByRole('button', { name: who, exact: true }).click();
    await tab.waitForURL((u) => u.origin === AUTH_URL);
    await tab.waitForTimeout(2000);
    return tab;
  };
  // With the keyboard: Enter on the link.
  let tab = await go('dave');
  obs('P refused there: the new tab at', tab.url(), 'says:', (await tab.evaluate(() => document.body.innerText)).slice(0, 300).replace(/\s+/g, ' '), '| status:', await tab.getByRole('status').allTextContents(), await tab.getByRole('alert').allTextContents());
  await looks(tab, 'P2-refused-tab');
  await looks(page, 'P3-waiting');
  obs('P first tab:', await text(page));
  await tab.close();
  // The provider shows no second factor this time.
  tab = await go('alice-password');
  obs('P no factor: the new tab says:', (await tab.evaluate(() => document.body.innerText)).replace(/\s+/g, ' '));
  await looks(tab, 'P4-nofactor-tab');
  await page.waitForTimeout(500);
  obs('P first tab still asks:', await signInDialog(page).isVisible(), await text(page));
  await tab.close();
  await signInDialog(page).getByRole('button', { name: 'Cancel' }).click();
  obs('P cancelled:', await form.getByRole('alert').allTextContents());
  await looks(page, 'P5-cancelled');
  await form.getByRole('button', { name: 'Create user' }).click();
  await page.waitForTimeout(1500);
  obs('P the same again after it: asked', await signInDialog(page).isVisible(), 'created', await created(page, name).isVisible());
  await context.close();
});

test('Q somebody else signs in at the provider', async ({ adminPage, browser }) => {
  const context: BrowserContext = await freshContext(browser);
  const page = await context.newPage();
  await page.goto('/');
  await providerSignIn(page, 'Keycloak (fake)', 'alice');
  await expect(page.getByTestId('user-menu')).toBeVisible();
  await makeUserAdmin(adminPage.request, page, uniqueName('kc-ub', 'x'));
  await page.route('**/api/v1/session/factor', (r) =>
    r.fulfill({ status: 403, json: { error: { code: 'second_factor_unavailable', reason: 'sign_in', message: 'x' } } }),
  );
  const name = uniqueName('kq', 'x');
  await newUser(page, name);
  await expect(signInDialog(page)).toBeVisible();
  const opened = context.waitForEvent('page');
  await page.keyboard.press('Enter');
  const tab = await opened;
  await tab.getByRole('button', { name: 'carl', exact: true }).click();
  await tab.waitForURL((u) => u.origin === AUTH_URL);
  await tab.waitForTimeout(2500);
  obs('Q the new tab says:', (await tab.evaluate(() => document.body.innerText)).replace(/\s+/g, ' '));
  await shot(tab, 'Q1-new-tab');
  obs('Q the first tab says:', await text(page));
  await looks(page, 'Q2-first-tab');
  await context.close();
});

test('G who is not asked: GitHub, Google, GitLab without maxAuthAge', async ({ adminPage, browser }) => {
  for (const p of ['GitHub (fake)', 'Google (fake)', 'GitLab (fake)', 'Example Corp (fake)']) {
    const context = await freshContext(browser);
    const page = await context.newPage();
    await page.goto('/');
    await providerSignIn(page, p, 'alice');
    await expect(page.getByTestId('user-menu')).toBeVisible();
    await makeUserAdmin(adminPage.request, page, uniqueName('g-ua', 'x'));
    const name = uniqueName('g', 'x');
    await newUser(page, name);
    await page.waitForTimeout(1500);
    obs('G', p, 'created', await created(page, name).isVisible(), 'asked', (await codeDialog(page).isVisible()) || (await signInDialog(page).isVisible()));
    await context.close();
  }
});

test('I the idle limit while the question is open', async ({ browser }) => {
  test.setTimeout(420_000);
  const context = await freshContext(browser, IDLE_URL);
  const page = await context.newPage();
  const alice = aliceOf('firefox');
  await signInAs(page, alice, '/admin/users');
  await page.reload();
  await newUser(page, uniqueName('idle', 'x'));
  await expect(codeDialog(page)).toBeVisible();
  const warn = page.getByRole('dialog', { name: 'You will be signed out soon' });
  await expect(warn).toBeVisible({ timeout: 130_000 });
  await shot(page, 'I1-warning');
  obs('I focus in the warning', await active(page));
  await page.keyboard.press('Enter');
  await expect(warn).toBeHidden();
  obs('I after Stay signed in: question', await codeDialog(page).isVisible(), await active(page));
  await expect(page.getByRole('heading', { name: 'Sign in to meshi' })).toBeVisible({ timeout: 200_000 });
  await shot(page, 'I2-out');
  obs('I signed out:', await page.getByRole('status').allTextContents(), 'question', await codeDialog(page).isVisible());
  await signInAs(page, alice, '/admin/users').catch((e: unknown) => obs('I sign in again', String(e)));
  obs('I in again at', page.url(), 'dialogs', await page.getByRole('dialog').count());
  await context.close();
});

test('S a script by docs/api.md', async ({ playwright }) => {
  // As a script with the cookie of alice's session, over http with the page's value.
  const r = await playwright.request.newContext({ baseURL: AUTH_URL });
  const alice = aliceOf('webkit');
  const pw = await r.post('/api/v1/auth/login/password', { headers: CSRF, data: { username: alice.name, password: alice.password } });
  const step = pw.headers()['x-meshi-page'] ?? '';
  const mfa = await r.post('/api/v1/auth/login/mfa', { headers: { ...CSRF, 'X-Meshi-Page': step }, data: { code: await freshCode(AUTH_URL, alice.secret!) } });
  const body = (await mfa.json()) as { factor?: { ticket: string; validUntil: string } };
  obs('S the last answer has', Object.keys(body), body.factor ? Object.keys(body.factor) : '', body.factor?.validUntil);
  const h = { ...CSRF, 'X-Meshi-Page': mfa.headers()['x-meshi-page'] ?? '' };
  const name = uniqueName('script', 'x');
  const without = await r.post('/api/v1/users', { headers: h, data: { name } });
  obs('S without the ticket', without.status(), await without.text());
  const withIt = await r.post('/api/v1/users', { headers: { ...h, 'X-Meshi-Factor': body.factor!.ticket }, data: { name } });
  obs('S with it', withIt.status());
  const token = await playwright.request.newContext({ baseURL: AUTH_URL, extraHTTPHeaders: { Authorization: 'Bearer e2e-admin-token-for-playwright-tests-only' } });
  const hosts = await token.get('/api/v1/hosts');
  const f = await token.post('/api/v1/session/factor', { data: {} });
  const u = await token.post('/api/v1/users', { data: { name: `${name}-t` } });
  obs('S bearer token', hosts.status(), f.status(), await f.text(), u.status(), await u.text());
  void pageHeader;
});
