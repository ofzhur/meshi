// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Users, sign-ins and fixtures of the sign-in suites (auth-*.spec.ts),
// against the dev servers of e2e/env.ts.

import { readFileSync } from 'node:fs';
import { test as base, expect, type APIResponse, type Browser, type BrowserContext, type Page } from '@playwright/test';
import {
  ALICE_PASSWORD,
  AUTH_PORT,
  AUTH_URL,
  LOCKED_PASSWORD,
  OLIVIA_PASSWORD,
  TEMPORARY_PASSWORD,
  auditLogPath,
  inUI,
} from './env';
import { devSeed, freshCode } from './totp';

/** A local user: name, password, and the base32 TOTP secret (null before enrolment). */
export interface LocalUser {
  name: string;
  password: string;
  secret: string | null;
}

const seeded = (name: string, password: string): LocalUser => ({ name, password, secret: devSeed(name) });

/** alice-<browser>: user-admin and admin in all namespaces. */
export const aliceOf = (browser: string) => seeded(`alice-${browser}`, ALICE_PASSWORD);
/** locked-<browser>: a viewer, for the lockout. */
export const lockedOf = (browser: string) => seeded(`locked-${browser}`, LOCKED_PASSWORD);
/** new-<browser>: a viewer with a temporary password and no TOTP yet. */
export const newUserOf = (browser: string): LocalUser => ({ name: `new-${browser}`, password: TEMPORARY_PASSWORD, secret: null });
/** olivia: operator in default, viewer in team-b. */
export const olivia = () => seeded('olivia', OLIVIA_PASSWORD);

/** The header every unsafe request of a browser page sends (the UI's client does). */
export const CSRF = { 'X-Meshi-CSRF': '1' } as const;

/**
 * The header with the page value: on an http address meshi answers a local
 * user's session only with it, and each sign-in step with that of the step
 * before. The page keeps it in PAGE_KEY of its sessionStorage.
 */
export const PAGE_HEADER = 'X-Meshi-Page';
export const PAGE_KEY = 'meshi.page';

/** The page value of a tab as a header, for requests of its context beside it; empty when it has none. */
export async function pageHeader(page: Page): Promise<Record<string, string>> {
  if (!page.url().startsWith('http')) return {};
  const value = await page.evaluate((key) => window.sessionStorage.getItem(key), PAGE_KEY);
  return value ? { [PAGE_HEADER]: value } : {};
}

/**
 * The header with the ticket of a second factor (ui/src/auth/factor.ts): meshi
 * wants it for what lets somebody in or gives a right. The page keeps it in
 * its memory only.
 */
export const FACTOR_HEADER = 'X-Meshi-Factor';

/** What a sign-in gives beside the cookies: the page value, and the ticket of the code ("" without one). */
export interface PageSecrets {
  value: string;
  ticket: string;
}

/** Every page and request of the context has the page value, as a tab that signed in, and sends the ticket if there is one. */
export async function givePageSecrets(context: BrowserContext, server: string, { value, ticket }: PageSecrets): Promise<void> {
  await context.setExtraHTTPHeaders({ [PAGE_HEADER]: value, ...(ticket ? { [FACTOR_HEADER]: ticket } : {}) });
  await context.addInitScript(
    ({ origin, key, value }) => {
      if (window.location.origin === origin) window.sessionStorage.setItem(key, value);
    },
    { origin: new URL(server).origin, key: PAGE_KEY, value },
  );
}

/** A name no earlier run or retry used: prefix-<browser>-<base36 time>. */
export function uniqueName(prefix: string, browser: string): string {
  return `${prefix}-${browser}-${Date.now().toString(36)}`;
}

/** The answer of a sign-in step. */
interface Step {
  next: string;
  factor?: { ticket: string };
}

/**
 * Signs a local user in through the API, as the sign-in page does: the
 * password, then a code. The session cookie lands in the context's cookie
 * jar, and its pages and requests have the page value and the ticket of the
 * code, which it returns.
 */
export async function apiSignIn(context: BrowserContext, server: string, user: LocalUser): Promise<PageSecrets> {
  const pw = await context.request.post(`${server}/api/v1/auth/login/password`, {
    headers: CSRF,
    data: { username: user.name, password: user.password },
  });
  expect(pw.status(), `password step of ${user.name}`).toBe(200);
  let step = (await pw.json()) as Step;
  let value = pw.headers()[PAGE_HEADER.toLowerCase()] ?? '';
  if (step.next === 'mfa') {
    if (!user.secret) throw new Error(`${user.name} has no TOTP secret`);
    const mfa = await context.request.post(`${server}/api/v1/auth/login/mfa`, {
      headers: { ...CSRF, [PAGE_HEADER]: value },
      data: { code: await freshCode(server, user.secret) },
    });
    expect(mfa.status(), `code step of ${user.name}`).toBe(200);
    step = (await mfa.json()) as Step;
    value = mfa.headers()[PAGE_HEADER.toLowerCase()] ?? '';
  }
  expect(step.next, `sign-in of ${user.name}`).toBe('done');
  expect(value, `page value of ${user.name}`).not.toBe('');
  const secrets = { value, ticket: step.factor?.ticket ?? '' };
  await givePageSecrets(context, server, secrets);
  return secrets;
}

/** The local user form of the sign-in page. */
export const localForm = (page: Page) => page.getByRole('form', { name: 'Sign in', exact: true });

/** Fills the user name and password into the sign-in page and sends them. */
export async function submitPassword(page: Page, name: string, password: string): Promise<void> {
  const form = localForm(page);
  await form.getByLabel('User name').fill(name);
  await form.getByLabel('Password', { exact: true }).fill(password);
  await form.getByRole('button', { name: 'Sign in', exact: true }).click();
}

/** The server a page is on: its origin. */
export const serverOf = (page: Page) => new URL(page.url()).origin;

/** Sends a fresh code of secret at the two-factor step. */
export async function submitCode(page: Page, secret: string, server = serverOf(page)): Promise<void> {
  const form = page.getByRole('form', { name: 'Two-factor authentication' });
  await form.getByLabel('Code', { exact: true }).fill(await freshCode(server, secret));
  await form.getByRole('button', { name: 'Verify' }).click();
}

/** A password the policy takes, different in every run. */
export const newPassword = () => `Quartz-meadow-${Date.now().toString(36)}7`;

/**
 * The first sign-in of a user with a temporary password, through the
 * page: the password, TOTP enrolment with the secret the page shows, the
 * recovery codes, a new password. Returns the user as it is afterwards
 * and the recovery codes.
 */
export async function firstSignIn(page: Page, user: LocalUser): Promise<{ user: LocalUser; codes: string[] }> {
  await page.goto('/');
  await submitPassword(page, user.name, user.password);

  await expect(page.getByRole('heading', { name: 'Set up two-factor authentication' })).toBeVisible();
  await expect(page.getByTestId('totp-qr')).toBeVisible();
  const secret = ((await page.getByTestId('totp-secret').textContent()) ?? '').replace(/\s+/g, '');
  expect(secret).toMatch(/^[A-Z2-7]{32}$/);
  const setup = page.getByRole('form', { name: 'Set up two-factor authentication' });
  await setup.getByLabel('Code', { exact: true }).fill(await freshCode(serverOf(page), secret));
  await setup.getByRole('button', { name: 'Confirm' }).click();

  await expect(page.getByRole('heading', { name: 'Save your recovery codes' })).toBeVisible();
  const codes = (await page.getByTestId('recovery-codes').getByRole('listitem').allTextContents()).map((c) => c.trim());
  expect(codes.length).toBeGreaterThanOrEqual(8);
  const next = page.getByRole('button', { name: 'Continue' });
  await expect(next).toBeDisabled();
  await page.getByLabel('I have saved these codes').check();
  await next.click();

  await expect(page.getByRole('heading', { name: 'Choose a new password' })).toBeVisible();
  const password = newPassword();
  const form = page.getByRole('form', { name: 'Choose a new password' });
  await form.getByLabel('New password', { exact: true }).fill(password);
  await form.getByLabel('Repeat the password', { exact: true }).fill(password);
  await form.getByRole('button', { name: 'Change password' }).click();
  await expect(page.getByTestId('user-menu')).toBeVisible();
  return { user: { name: user.name, password, secret }, codes };
}

/** The offer of a new authenticator app right after a sign-in with a recovery code. */
export const newAppDialog = (page: Page) => page.getByRole('dialog', { name: 'Phone lost? Set up a new app now' });

/** Says "Not now" to it, once it says how many codes are left. */
export async function declineNewApp(page: Page, left: string): Promise<void> {
  const dialog = newAppDialog(page);
  await expect(dialog).toContainText(left);
  await dialog.getByRole('button', { name: 'Not now' }).click();
  await expect(dialog).toHaveCount(0);
}

/**
 * Sets up a new authenticator app in the open dialog, which shows its QR code: the
 * first code, then the recovery codes. Returns the secret and the codes.
 */
export async function setUpNewApp(page: Page): Promise<{ secret: string; codes: string[] }> {
  const setup = page.getByRole('form', { name: 'Set up the authenticator app' });
  await expect(setup.getByTestId('totp-qr')).toBeVisible();
  const secret = ((await setup.getByTestId('totp-secret').textContent()) ?? '').replace(/\s+/g, '');
  expect(secret).toMatch(/^[A-Z2-7]{32}$/);
  await setup.getByLabel('Code', { exact: true }).fill(await freshCode(serverOf(page), secret));
  await setup.getByRole('button', { name: 'Confirm' }).click();
  const saved = page.getByRole('dialog', { name: 'Save your recovery codes' });
  await expect(saved).toBeVisible();
  const codes = (await saved.getByTestId('recovery-codes').getByRole('listitem').allTextContents()).map((c) => c.trim());
  await saved.getByLabel('I have saved these codes').check();
  await saved.getByRole('button', { name: 'Continue' }).click();
  await expect(saved).toHaveCount(0);
  return { secret, codes };
}

/** Opens the user menu (sessions only). */
export async function openUserMenu(page: Page) {
  await page.getByTestId('user-menu').click();
  const menu = page.getByRole('menu');
  await expect(menu).toBeVisible();
  return menu;
}

/** Signs out through the user menu and waits for the sign-in page. */
export async function signOutFromMenu(page: Page): Promise<void> {
  const menu = await openUserMenu(page);
  await menu.getByRole('menuitem', { name: 'Sign out' }).click();
  await expect(page.getByRole('heading', { name: 'Sign in to meshi' })).toBeVisible();
}

/**
 * Signs in with an identity provider from the sign-in page: the
 * provider's button, then the person's button on the fake's page. It
 * returns once the browser is back on meshi.
 */
export async function providerSignIn(page: Page, provider: string, person: string): Promise<void> {
  const meshi = serverOf(page);
  await page.getByRole('link', { name: `Sign in with ${provider}` }).click();
  // The fakes run on the other loopback name: another site.
  await expect(page).not.toHaveURL((u) => u.origin === meshi);
  await page.getByRole('button', { name: person, exact: true }).click();
  await page.waitForURL((u) => u.origin === meshi);
}

/** The code of an API error answer: {"error": {"code": ..., "message": ...}}. */
export async function errorCode(r: APIResponse): Promise<string> {
  const body = (await r.json()) as { error?: { code?: string } };
  return body.error?.code ?? '';
}

/** The session of a page as GET /api/v1/session answers it; null on a 401. */
export async function currentSession(page: Page, server: string): Promise<{ name: string; principal: string } | null> {
  const r = await page.request.get(`${server}/api/v1/session`, { headers: await pageHeader(page) });
  if (r.status() === 401) return null;
  expect(r.status()).toBe(200);
  const s = (await r.json()) as { principal: { name: string }; session?: { name: string } };
  return { name: s.session?.name ?? '', principal: s.principal.name };
}

/** The audit log of a sign-in suite's dev server, one event per line. */
export interface AuditEvent {
  time: string;
  event: string;
  outcome: string;
  actor: { name: string; kind: string; method?: string; session?: string };
  reason?: string;
  target?: { kind: string; namespace?: string; name: string };
  details?: Record<string, string>;
}

export function auditEvents(port: number = AUTH_PORT): AuditEvent[] {
  return readFileSync(inUI(auditLogPath(port)), 'utf8')
    .split('\n')
    .filter((l) => l.trim() !== '')
    .map((l) => JSON.parse(l) as AuditEvent);
}

/** The events of a dev server's audit log at or after since (ms since the epoch). */
export function auditSince(since: number, port: number = AUTH_PORT): AuditEvent[] {
  return auditEvents(port).filter((e) => Date.parse(e.time) >= since);
}

/** A browser context on the main sign-in server, signed out. */
export async function freshContext(browser: Browser, baseURL: string = AUTH_URL): Promise<BrowserContext> {
  return browser.newContext({ baseURL });
}

interface AuthWorkerFixtures {
  /** The cookies of a session of alice-<browser> at AUTH_URL, its page value and the ticket of its code, made once per worker. */
  adminState: { storageState: Awaited<ReturnType<BrowserContext['storageState']>>; secrets: PageSecrets };
}

interface AuthTestFixtures {
  /** A page signed in as alice-<browser> (user-admin and admin). Never sign it out: the worker's tests share the session. */
  adminPage: Page;
}

/**
 * test with alice-<browser>'s session. One sign-in per worker keeps the
 * TOTP steps for the sign-ins the specs are about.
 */
export const test = base.extend<AuthTestFixtures, AuthWorkerFixtures>({
  adminState: [
    async ({ browser, browserName }, use) => {
      const context = await browser.newContext({ baseURL: AUTH_URL });
      const secrets = await apiSignIn(context, AUTH_URL, aliceOf(browserName));
      const storageState = await context.storageState();
      await context.close();
      await use({ storageState, secrets });
    },
    { scope: 'worker' },
  ],
  adminPage: async ({ browser, adminState }, use) => {
    const context = await browser.newContext({ baseURL: AUTH_URL, storageState: adminState.storageState });
    await givePageSecrets(context, AUTH_URL, adminState.secrets);
    const page = await context.newPage();
    await use(page);
    await context.close();
  },
});

export { expect };
