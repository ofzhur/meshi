// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// New servers that meshi moves to the rescue system by itself: those that these
// tests order in the project of new-servers-demo, an account of their own. Nobody
// asks meshi for anything but a sync, which would come within a minute anyway.

import { expect, test, type APIRequestContext, type Page } from '@playwright/test';
import { ADMIN_TOKEN, ARRIVAL_ACCOUNT, ARRIVAL_TOKEN, arrivalISP } from './env';
import { signIn } from './helpers';
import { apiOf, headers, pageOf } from './rescue';

// Its login, its shutdown, and the start of the rescue system.
const MOVE_TIMEOUT = 4 * 60_000;

interface Ordered {
  namespace: string;
  name: string;
  title: string;
}

/** What these tests read of the host in the API. */
interface Answer {
  phase: string;
  power: string;
  acquisition: { state: string; arrival: string; arrivalMessage: string };
  rescue: { state: string; by: string; clean: boolean | null; message: string } | null;
  hold: { reason: string } | null;
  lastOperation: { action: string; state: string; requestedBy: string; reason: string } | null;
}

/** Somebody orders a server at the ISP, with the account's key. */
async function order(request: APIRequestContext, name: string, image = 'debian-12'): Promise<Ordered> {
  const title = `${name}-${Date.now().toString(36)}`;
  const r = await request.post(`${arrivalISP()}/servers`, { headers: { Authorization: `Bearer ${ARRIVAL_TOKEN}` }, data: { name: title, image } });
  expect(r.status()).toBe(201);
  const { server } = (await r.json()) as { server: { id: number } };
  return { namespace: 'default', name: `${ARRIVAL_ACCOUNT}-${server.id}`, title };
}

async function sync(request: APIRequestContext) {
  const r = await request.post(`/api/v1/accounts/default/${ARRIVAL_ACCOUNT}/sync`, { headers });
  expect(r.status()).toBe(202);
}

/** The host as the API says it; null before the sync that finds its server. */
async function read(request: APIRequestContext, host: Ordered): Promise<Answer | null> {
  const r = await request.get(apiOf(host), { headers });
  return r.ok() ? ((await r.json()) as Answer) : null;
}

const until = (request: APIRequestContext, host: Ordered, what: (h: Answer) => unknown) =>
  expect.poll(async () => what((await read(request, host)) ?? ({ acquisition: {} } as Answer)), { timeout: MOVE_TIMEOUT });

/** The requests of the browser that change something; asking what a decision about the disks would mean does not. */
function changes(page: Page): string[] {
  const asked: string[] = [];
  page.on('request', (r) => {
    const { pathname } = new URL(r.url());
    if (r.method() !== 'GET' && pathname.startsWith('/api/v1/hosts') && !pathname.endsWith('/disks/plan')) asked.push(`${r.method()} ${pathname}`);
  });
  return asked;
}

test('a server that somebody orders comes to wait in the rescue system by itself, ready for an install', async ({ page, request }) => {
  test.setTimeout(6 * 60_000);
  const asked = changes(page);
  const host = await order(request, 'e2e-fresh');
  await sync(request);
  await until(request, host, (h) => h.acquisition.arrival).toBe('New');

  await signIn(page, ADMIN_TOKEN, pageOf(host));
  await expect(page.getByRole('heading', { level: 1, name: host.title })).toBeVisible();
  const panel = page.getByTestId('rescue-panel');
  await expect(panel.getByTestId('rescue-said')).toContainText(/^(A new server: meshi |Ready for an install since )/);
  await expect(panel.getByTestId('rescue-state')).toHaveText('ready', { timeout: MOVE_TIMEOUT });
  await expect(panel.getByTestId('rescue-clean')).toHaveText('Its old system was shut down cleanly: the server was off before meshi started it there.');
  await expect(page.getByTestId('phase-badge')).toHaveText('Available');
  await expect(panel.getByRole('button', { name: 'Install OS…' })).toBeEnabled();
  await expect(page.getByTestId('disks-decision')).toContainText("Decided by the account's rule for new servers");
  await expect(page.getByTestId('history-entry').filter({ hasText: 'a new server: meshi moves it to the rescue system by itself' })).toBeVisible();
  await expect(page.getByTestId('last-operation')).toContainText('requested by meshi');
  expect(asked).toEqual([]);
  expect(await read(request, host)).toMatchObject({
    phase: 'Available',
    acquisition: { state: 'acquired', arrival: 'New' },
    rescue: { state: 'Ready', by: 'meshi', clean: true },
    lastOperation: { action: 'acquire-rescue', state: 'Succeeded', requestedBy: 'meshi', reason: 'new server' },
  });

  // The account says that this is what it does.
  await page.goto('/accounts');
  const card = page.getByRole('region', { name: `Account ${ARRIVAL_ACCOUNT}` });
  await expect(card.getByTestId('account-new-servers')).toHaveText('New servers: made ready by meshi');
  await expect(card.getByTestId('new-servers-since')).toContainText('meshi moves a new server there by itself: one that comes after ');
});

test('one with the disks of another server is left to a person, and runs on', async ({ page, request }) => {
  test.setTimeout(6 * 60_000);
  const host = await order(request, 'e2e-copy', 'snapshot');
  await sync(request);
  await until(request, host, (h) => h.acquisition.arrivalMessage ?? '').not.toBe('');
  const left = (await read(request, host))!;
  expect(left).toMatchObject({ phase: 'Pending', acquisition: { arrival: 'Before' }, lastOperation: { action: 'acquire' } });

  await signIn(page, ADMIN_TOKEN, pageOf(host));
  const panel = page.getByTestId('rescue-panel');
  await expect(panel.getByTestId('rescue-state')).toHaveText('not there');
  await expect(panel.getByTestId('rescue-said')).toContainText(`a new server that meshi left to a person: ${left.acquisition.arrivalMessage}`);
  await expect(panel.getByRole('button', { name: 'Make ready for an install…' })).toBeEnabled();
  await expect(page.getByTestId('history-entry').filter({ hasText: 'a new server that meshi leaves to a person' })).toBeVisible();
});

test('somebody leaves one alone before its move begins: it runs on, and meshi asks for nothing again', async ({ page, request }) => {
  test.setTimeout(8 * 60_000);
  // meshi moves one new server at a time: the other one waits for its turn.
  const both = [await order(request, 'e2e-first'), await order(request, 'e2e-second')];
  await sync(request);
  let waits: Ordered | undefined;
  await expect
    .poll(
      async () => {
        const [a, b] = await Promise.all(both.map((h) => read(request, h)));
        const moves = (h: Answer | null | undefined, state: string) => h?.lastOperation?.action === 'acquire-rescue' && h.lastOperation.state === state;
        waits = moves(a, 'Running') && moves(b, 'Pending') ? both[1] : moves(b, 'Running') && moves(a, 'Pending') ? both[0] : undefined;
        return waits !== undefined;
      },
      { timeout: MOVE_TIMEOUT, intervals: [500] },
    )
    .toBe(true);
  const goes = both.find((h) => h !== waits)!;

  await signIn(page, ADMIN_TOKEN, pageOf(waits!));
  const panel = page.getByTestId('rescue-panel');
  await expect(panel.getByTestId('rescue-said')).toContainText(/^A new server: meshi moves it there by itself/);
  await panel.getByRole('button', { name: 'Leave alone…' }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog).toContainText('It is a new server: meshi does not move it to the rescue system by itself then.');
  await dialog.getByRole('textbox').fill('e2e: somebody uses it');
  await dialog.getByRole('button', { name: 'Leave it alone' }).click();
  await expect(page.getByTestId('phase-badge')).toHaveText('Held');

  // The other one goes on, and this one stays as it is.
  await until(request, goes, (h) => h.rescue?.state).toBe('Ready');
  const held = (await read(request, waits!))!;
  expect(held).toMatchObject({ phase: 'Held', power: 'on', acquisition: { arrival: 'Before' } });
  expect(held.lastOperation).not.toMatchObject({ action: 'acquire-rescue', state: 'Succeeded' });
  expect(held.rescue?.state ?? 'NotThere').toBe('NotThere');
});
