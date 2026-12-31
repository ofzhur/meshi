// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Terminals on hosts: the built page with the real library, under meshi's own
// headers, on the made-up shells of the dev server (hack/devserver/shell.go). The
// tests follow each other: the first one confirms the host key of the project's
// server, and the last but one gives it another.

import { readFile } from 'node:fs/promises';
import net from 'node:net';
import { devices, type Browser, type BrowserContext, type Locator, type Page } from '@playwright/test';
import { aliceOf, auditSince, currentSession, expect, localForm, pageHeader, providerSignIn, signOutFromMenu, submitCode, submitPassword, test } from './auth';
import { ADMIN_TOKEN, SHELL_NODE, SHELL_STRICT, SHELL_TALOS, SHELL_WEB, shellOf, SPARE, TERMINAL_PORT, TERMINAL_URL, terminalTalosFile } from './env';
import { PHONE, signInAs } from './helpers';
import { apiOf, ended, eraseDecided, pageOf, RESCUE_TIMEOUT } from './rescue';
import { freshCode } from './totp';

// Some wait for the next code of the app, which comes every 30 seconds.
test.describe.configure({ mode: 'serial', timeout: 150_000 });
test.use({ baseURL: TERMINAL_URL });

type Server = ReturnType<typeof shellOf>;
const hostPage = (server: Server) => `/hosts/${server.namespace}/${server.name}`;
const terminalPage = (server: Server) => `${hostPage(server)}/terminal`;
const hostAPI = (server: Server) => `${TERMINAL_URL}/api/v1${hostPage(server)}`;
const bearer = { Authorization: `Bearer ${ADMIN_TOKEN}` };

/** What stands in the terminal. */
const screenOf = (page: Page): Locator => page.getByTestId('terminal').locator('.xterm-rows');
const keysOf = (page: Page, server: Server) => page.getByLabel(`Terminal on ${server.title}`, { exact: true });
const promptOf = (server: Server) => `root@${server.title}:~#`;
const askForm = (page: Page) => page.getByTestId('terminal-ask');
const codeField = (page: Page) => page.getByLabel('Code from your authenticator app');
const openButton = (page: Page) => page.getByRole('button', { name: 'Open', exact: true });
const tick = (page: Page) => page.getByRole('checkbox', { name: "This is the server's key" });

/** What the browser said that no page of meshi should have it say: meshi's own rules for the page were broken, or a script failed. */
const complaints = new WeakMap<Page, string[]>();
function listen(page: Page): string[] {
  const said: string[] = [];
  complaints.set(page, said);
  page.on('pageerror', (err) => said.push(err.message));
  page.on('console', (m) => {
    // The pages of the fake identity providers, on localhost, have rules of their own.
    if (/content.security.policy|refused to/i.test(m.text()) && !m.text().includes('http://localhost:')) said.push(m.text());
  });
  return said;
}

test.beforeEach(({ context }) => {
  context.on('page', listen);
});
test.afterEach(({ context }) => {
  for (const page of context.pages()) expect(complaints.get(page) ?? []).toEqual([]);
});

/** Runs a line in the shell, and waits for its answer. */
async function run(page: Page, line: string, answer: string | RegExp): Promise<void> {
  await page.keyboard.type(line);
  await page.keyboard.press('Enter');
  await expect(screenOf(page)).toContainText(answer);
}

/** Waits for the shell; before that, gives what the page asks for: a click, the key on the first time, and a code. */
async function toShell(page: Page, server: Server, user = aliceOf(server.title.replace('shell-', ''))): Promise<void> {
  const form = askForm(page);
  const shell = screenOf(page).getByText(promptOf(server)).first();
  await expect(form.or(shell).first()).toBeVisible();
  if (await form.isVisible()) {
    await expect(openButton(page)).toBeVisible();
    if (await tick(page).isVisible()) await tick(page).check();
    if (await codeField(page).isVisible()) await codeField(page).fill(await freshCode(TERMINAL_URL, user.secret!));
    await openButton(page).click();
  }
  await expect(shell).toBeVisible();
  await expect(keysOf(page, server)).toBeFocused();
}

/**
 * Signs alice in, and opens a terminal in a tab of its own: that tab has the proof of
 * her second factor from the first one, so nobody types another code.
 */
async function shellTab(page: Page, server: Server, user = aliceOf(server.title.replace('shell-', ''))): Promise<Page> {
  await signInAs(page, user);
  const tab = await page.context().newPage();
  await tab.goto(terminalPage(server));
  await toShell(tab, server, user);
  return tab;
}

/** Points at a text in the terminal. The library takes the mouse above its text, so the browser finds no element under it. */
async function pointAt(page: Page, text: string): Promise<{ x: number; y: number }> {
  const box = await screenOf(page).getByText(text).last().boundingBox();
  if (!box) throw new Error(`${text} is not on the screen`);
  // The text may be in one element with what stands before it: its end is at the end of that.
  return { x: box.x + box.width - 12, y: box.y + box.height / 2 };
}

/** Puts a text into the clipboard of the browser, as another page does. */
async function copy(context: BrowserContext, back: Page, text: string): Promise<void> {
  const other = await context.newPage();
  await other.setContent('<textarea></textarea>');
  const field = other.locator('textarea');
  await field.evaluate((el: HTMLTextAreaElement, value) => (el.value = value), text);
  await field.focus();
  await other.keyboard.press('ControlOrMeta+a');
  await other.keyboard.press('ControlOrMeta+c');
  await other.close();
  await back.bringToFront();
}

const pasteKeys = process.platform === 'darwin' ? 'Meta+v' : 'Control+Shift+V';

test('a key and a code open a shell; what is typed gets there, and what comes back is on the screen', async ({ page, browserName }) => {
  const since = Date.now();
  const server = shellOf(browserName);
  const alice = aliceOf(browserName);
  await signInAs(page, alice);
  // A page that is loaded anew has no ticket: no other tab has one either.
  await page.goto(terminalPage(server));
  await expect(page).toHaveTitle(`${server.title} – terminal`);
  const form = askForm(page);
  await expect(page.getByTestId('terminal-login')).toHaveText(`Logs in as root on ${server.address}, port 22, with the account's key.`);
  await expect(form).toContainText(/SHA256:[A-Za-z0-9+/]{43}/);
  await expect(codeField(page)).toBeVisible();
  // When this test is run once more, somebody confirmed the key already.
  const first = await tick(page).isVisible();
  if (first) await expect(form).toContainText('for k in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf "$k"; done');

  // Without the tick there is no way on, and the code is not used up.
  await codeField(page).fill(await freshCode(TERMINAL_URL, alice.secret!));
  await page.keyboard.press('Enter');
  if (first) {
    await expect(form.getByRole('alert')).toContainText('Compare the key');
    await expect(tick(page)).toBeFocused();
    await page.keyboard.press('Space');
    await page.keyboard.press('Enter');
  }

  await expect(screenOf(page)).toContainText(promptOf(server));
  await expect(keysOf(page, server)).toBeFocused();
  await expect(page.getByTestId('terminal-target')).toHaveText(`root@${server.address}, port 22`);
  await expect(page.getByTestId('terminal-ends')).toContainText('ends at');
  await run(page, 'echo a word from here', 'a word from here');
  await run(page, 'uptime', 'load average');

  // Every key gets there once, and as the shell wants it.
  await run(page, 'keys', 'Press keys.');
  await page.keyboard.press('Tab');
  await expect(screenOf(page)).toContainText('09');
  await page.keyboard.press('Control+c');
  await expect(screenOf(page)).toContainText('03');
  await page.keyboard.press('ArrowUp');
  await expect(screenOf(page)).toContainText('1b 5b 41');
  await page.keyboard.press('Escape');
  await expect(screenOf(page)).toContainText(/\n?1b\s+"\\x1b"/);
  await page.keyboard.insertText('ü');
  await expect(screenOf(page)).toContainText('c3 bc');
  await page.keyboard.press('Control+d');

  // The size of the window is the terminal's.
  await run(page, 'size', /\d+ columns, \d+ rows/);
  const wide = await sizeOf(page);
  await page.setViewportSize({ width: 700, height: 500 });
  await expect(async () => {
    await run(page, 'size', /\d+ columns, \d+ rows/);
    const narrow = await sizeOf(page);
    expect(narrow.cols).toBeLessThan(wide.cols);
    expect(narrow.rows).toBeLessThan(wide.rows);
  }).toPass();

  // The host's history and the audit log name the shell, and nothing that was typed in it.
  const opened = auditSince(since, TERMINAL_PORT).find((e) => e.event === 'shell.opened' && e.outcome === 'success');
  expect(opened).toMatchObject({ actor: { name: `user:${alice.name}` }, target: { name: server.name }, details: { user: 'root' } });
  expect(JSON.stringify(auditSince(since, TERMINAL_PORT))).not.toContain('a word from here');
});

/** The last size that the shell printed. */
async function sizeOf(page: Page): Promise<{ cols: number; rows: number }> {
  const all = [...((await screenOf(page).textContent()) ?? '').matchAll(/(\d+) columns, (\d+) rows/g)];
  const last = all.at(-1);
  if (!last) throw new Error('the shell said no size');
  return { cols: Number(last[1]), rows: Number(last[2]) };
}

test('one click opens the next one from the host page; it ends, stays readable, and opens again', async ({ page, context, browserName }) => {
  const server = shellOf(browserName);
  await signInAs(page, aliceOf(browserName));
  await page.goto(hostPage(server));
  await expect(page.getByTestId('ssh-command')).toContainText(`ssh root@${server.address}`);
  // The library comes with the terminal's page only.
  const library = (p: Page) => p.evaluate(() => performance.getEntriesByType('resource').filter((r) => /xterm|TerminalPage/.test(r.name)).length);
  expect(await library(page)).toBe(0);
  // The ticket went with the page: a code, once.
  const opens = context.waitForEvent('page');
  await page.getByRole('link', { name: 'Terminal', exact: true }).click();
  const tab = await opens;
  await toShell(tab, server);
  expect(await library(tab)).toBeGreaterThan(1);
  await run(tab, 'echo the first one', 'the first one');

  // The second tab gets the ticket from the first: nobody is asked anything.
  await page.bringToFront();
  const opensAnother = context.waitForEvent('page');
  await page.getByRole('link', { name: 'Terminal', exact: true }).click();
  const second = await opensAnother;
  await expect(screenOf(second)).toContainText(promptOf(server));
  await expect(askForm(second)).toHaveCount(0);
  await expect(keysOf(second, server)).toBeFocused();
  await expect(screenOf(second)).not.toContainText('the first one');

  // exit gives the keys back to the page, whose words come first then.
  for (const n of ['one', 'two', 'three', 'four']) {
    await second.keyboard.type('help');
    await second.keyboard.press('Enter');
    await run(second, `echo help ${n}`, `help ${n}`);
  }
  await second.keyboard.type('exit');
  await second.keyboard.press('Enter');
  const end = second.getByTestId('terminal-end');
  await expect(end).toContainText('The shell ended.');
  await expect(end).toBeFocused();
  await expect(second).toHaveTitle(`${server.title} – terminal ended`);
  await expect(second.getByTestId('terminal-said')).toContainText('The terminal ended. The shell ended.');
  await expect(screenOf(second)).toContainText('exit');
  await second.keyboard.type('typed into nothing');
  await expect(screenOf(second)).not.toContainText('typed into nothing');
  // The text is there to be read, without a mouse too.
  const welcome = 'Welcome to a server that is not there.';
  await expect(screenOf(second)).not.toContainText(welcome);
  await second.keyboard.press('Shift+Tab');
  await expect(keysOf(second, server)).toBeFocused();
  // The text moves once more when what stands below it takes some of its place.
  await expect(async () => {
    await second.keyboard.press('Home');
    await expect(screenOf(second).getByText(welcome)).toBeInViewport({ ratio: 1, timeout: 500 });
  }).toPass();
  await second.keyboard.press('End');
  await expect(screenOf(second)).not.toContainText(welcome);
  await second.keyboard.press('PageUp');
  await expect(screenOf(second)).not.toContainText('help four');
  await second.keyboard.press('Tab');
  await expect(second.getByRole('button', { name: 'Open again' })).toBeFocused();
  await second.keyboard.press('Enter');
  await expect(second.getByTestId('terminal-end')).toHaveCount(0);
  await expect(screenOf(second)).toContainText(promptOf(server));
  await run(second, 'echo here again', 'here again');

  // A tab with a shell asks before it closes.
  const asked = second.waitForEvent('dialog');
  await second.close({ runBeforeUnload: true });
  const dialog = await asked;
  expect(dialog.type()).toBe('beforeunload');
  await dialog.dismiss();
  await run(second, 'echo still here', 'still here');
  await second.getByRole('button', { name: 'End', exact: true }).click();
  await expect(second.getByTestId('terminal-end')).toContainText('You ended the terminal.');
  const questions: string[] = [];
  second.on('dialog', (d) => {
    questions.push(d.type());
    void d.accept();
  });
  await second.goto(hostPage(server));
  expect(questions).toEqual([]);
  await second.close();

  // The first one is another one.
  await tab.bringToFront();
  await run(tab, 'echo untouched', 'untouched');
});

test('a paste is cleaned, and asked about where the shell would run it', async ({ page: first, context, browserName }) => {
  const server = shellOf(browserName);
  const page = await shellTab(first, server);

  await copy(context, page, 'echo one\x1b[201~\necho two\n');
  await page.keyboard.press(pasteKeys);
  const question = page.getByRole('dialog', { name: 'Paste 2 lines?' });
  await expect(question.getByTestId('paste-text')).toHaveText('echo one\necho two\n', { useInnerText: true });
  await question.getByRole('button', { name: 'Cancel' }).click();
  await expect(keysOf(page, server)).toBeFocused();
  await run(page, 'echo nothing came', 'nothing came');
  await expect(screenOf(page)).not.toContainText('echo one');

  await page.keyboard.press(pasteKeys);
  await question.getByRole('button', { name: 'Paste', exact: true }).click();
  await expect(screenOf(page)).toContainText(`${promptOf(server)} echo two`);

  // With brackets the lines wait for Enter, and the end mark in the text frees nothing.
  await run(page, 'brackets on', promptOf(server));
  await run(page, 'keys', 'Press keys.');
  await page.keyboard.press(pasteKeys);
  await expect(screenOf(page)).toContainText('1b 5b 32 30 30 7e 65 63 68 6f 20 6f 6e 65 0d 65 63 68 6f 20 74 77 6f 0d 1b 5b 32 30 31 7e');
  await expect(question).toHaveCount(0);
  await page.keyboard.press('Control+d');

  // What is selected is copied with Ctrl+C, and the next one interrupts.
  await page.keyboard.type('echo copied');
  const word = await pointAt(page, 'echo copied');
  await page.mouse.dblclick(word.x, word.y);
  await page.keyboard.press(process.platform === 'darwin' ? 'Meta+c' : 'Control+c');
  await expect(screenOf(page)).not.toContainText('^C');
  await page.keyboard.press('Control+c');
  await expect(screenOf(page)).toContainText('^C');
});

test('a server can write on the screen, and nothing else', async ({ page: first, browserName }) => {
  const server = shellOf(browserName);
  const page = await shellTab(first, server);
  const size = await page.evaluate(() => [window.innerWidth, window.innerHeight]);
  const pages = page.context().pages().length;

  await run(page, 'tries', 'the link leads nowhere.');
  const link = await pointAt(page, 'This looks like a link.');
  await page.mouse.move(link.x, link.y);
  await page.mouse.click(link.x, link.y);
  await expect(page).toHaveTitle(`${server.title} – terminal`);
  expect(await page.evaluate(() => [window.innerWidth, window.innerHeight])).toEqual(size);
  expect(page.context().pages()).toHaveLength(pages);
  await expect(page.getByTestId('terminal').locator('a')).toHaveCount(0);
  await expect(page.getByTestId('terminal-target')).toHaveText(`root@${server.address}, port 22`);

  // More than anybody reads: the page goes on, and Ctrl+C gets through.
  await page.keyboard.press('Control+c');
  await page.keyboard.type('flood');
  await page.keyboard.press('Enter');
  await expect(screenOf(page)).toContainText('meshi meshi meshi');
  await page.keyboard.press('Control+c');
  await run(page, 'echo after the flood', 'after the flood');

  // Letters that the browser has never drawn, without end: End works.
  await page.keyboard.type('flood marks');
  await page.keyboard.press('Enter');
  await expect(screenOf(page)).toContainText(/(\p{L}\p{M}{3}){20}/u);
  await page.getByRole('button', { name: 'End', exact: true }).click();
  await expect(page.getByTestId('terminal-end')).toContainText('You ended the terminal.');
});

test('a server without SSH, one that gives no terminal, and one of a cluster say so', async ({ page: first, context, browserName }) => {
  await signInAs(first, aliceOf(browserName));
  const page = await context.newPage();

  await page.goto(hostPage(SHELL_TALOS));
  await expect(page.getByRole('link', { name: 'Terminal', exact: true })).toBeVisible();
  await page.goto(terminalPage(SHELL_TALOS));
  const why = page.getByTestId('terminal-stood').or(page.getByTestId('terminal-blocked'));
  await expect(why).toContainText('This server does not accept SSH, so there is no terminal for it.');
  await expect(why).toContainText('talosctl');
  await expect(codeField(page)).toHaveCount(0);

  await page.goto(terminalPage(SHELL_STRICT));
  await expect(openButton(page)).toBeVisible();
  // Another browser's test here may have confirmed the key.
  if (await tick(page).isVisible()) await tick(page).check();
  await openButton(page).click();
  await expect(page.getByTestId('terminal-stood')).toContainText('restrict,pty');

  await page.goto(terminalPage(SHELL_NODE));
  await expect(page.getByTestId('line-claimed')).toContainText("demo-worker-1: what is on it is the cluster's.");
  if (await tick(page).isVisible()) await tick(page).check();
  const name = page.getByLabel(`Type the host's object name ${SHELL_NODE.name}`);
  await name.fill(SHELL_NODE.title);
  await openButton(page).click();
  await expect(name).toBeFocused();
  await expect(page.getByTestId('terminal')).toHaveCount(0);
  await name.fill(SHELL_NODE.name);
  await openButton(page).click();
  await expect(screenOf(page)).toContainText(promptOf(SHELL_NODE));
  await page.keyboard.type('exit');
  await page.keyboard.press('Enter');
  await page.getByRole('button', { name: 'Open again' }).click();
  await expect(name).toHaveValue('');
});

test('the page of a claimed host offers nothing that the API refuses there', async ({ page, request, browserName }) => {
  await signInAs(page, aliceOf(browserName));
  await page.goto(hostPage(SHELL_NODE));
  await expect(page.getByTestId('phase-badge')).toHaveText('Claimed');
  await expect(page.getByTestId('overview-panel')).toContainText('MeshiMachine default/demo-worker-1');
  await expect(page.getByRole('button', { name: 'Refresh', exact: true })).toBeVisible();
  await expect(page.getByTestId('archive-panel')).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Delete from inventory' })).toHaveCount(0);
  await page.getByRole('button', { name: 'More actions' }).click();
  await expect(page.getByRole('menuitem')).toHaveText(['Power off (hard)…', 'Reset…']);

  // The shared token is an admin's, and force changes nothing.
  const claimed = `${SHELL_NODE.title} is claimed by meshimachine default/demo-worker-1: what is on it is the cluster's`;
  for (const data of [{ action: 'release' }, { action: 'release', force: true }, { action: 'release', params: { disks: 'free' } }, { action: 'hold' }]) {
    const answer = await request.post(`${hostAPI(SHELL_NODE)}/actions`, { headers: bearer, data });
    expect(answer.status(), JSON.stringify(data)).toBe(409);
    expect(((await answer.json()) as { error: { message: string } }).error.message).toBe(claimed);
  }
});

test('a server on which meshi installed Talos says so, before anybody asks for a terminal', async ({ page, request, browserName }) => {
  test.setTimeout(RESCUE_TIMEOUT + 150_000);
  // Another browser's test here may have installed it.
  const { ssh } = (await (await request.get(apiOf(SPARE), { headers: bearer })).json()) as { ssh: { terminalProblem: string } };
  if (ssh.terminalProblem !== 'no-ssh') {
    await ended(request);
    const params = { profile: 'talos-1.15', hostname: 'cp-01', decision: await eraseDecided(request) };
    const machineConfig = await readFile(terminalTalosFile(), 'utf8');
    const asked = await request.post(`${apiOf(SPARE)}/actions`, { headers: bearer, data: { action: 'install', confirm: SPARE.name, params, machineConfig } });
    expect(asked.status()).toBe(202);
    const { operation } = (await asked.json()) as { operation: { id: string } };
    expect(await ended(request, SPARE, operation.id)).toBe('install Succeeded');
  }
  await signInAs(page, aliceOf(browserName));
  await page.goto(pageOf(SPARE));
  await expect(page.getByTestId('inspection-panel')).toContainText('Talos has no SSH.');
  await expect(page.getByRole('link', { name: 'Terminal', exact: true })).toBeVisible();
  await page.goto(`${pageOf(SPARE)}/terminal`);
  const why = page.getByTestId('terminal-blocked');
  await expect(why).toContainText('This server does not accept SSH, so there is no terminal for it.');
  await expect(why).toContainText('talosctl');
  await expect(openButton(page)).toHaveCount(0);
});

test('a sign-out in another tab ends the terminal', async ({ page, browserName }) => {
  const tab = await shellTab(page, shellOf(browserName));
  await page.bringToFront();
  await signOutFromMenu(page);
  await expect(localForm(tab)).toBeVisible();
  await expect(tab.getByTestId('terminal')).toHaveCount(0);
});

test('right after a sign-in at a provider that tells of a second factor nobody is asked for a code', async ({ page, browserName }) => {
  const server = shellOf(browserName);
  await page.goto(terminalPage(server));
  await providerSignIn(page, 'Keycloak (fake)', 'alice');
  // They come back to the terminal, not to the list of hosts.
  await expect(page).toHaveURL(new RegExp(`${terminalPage(server)}$`));
  // It was not the button that led here: the page says where it goes, and waits.
  await expect(openButton(page)).toBeVisible();
  await expect(codeField(page)).toHaveCount(0);
  await toShell(page, server);
  expect((await currentSession(page, TERMINAL_URL))?.principal).toMatch(/^user:/);
  expect(await pageHeader(page)).toBeDefined();
});

test('another site that sends somebody here, who types, opens no terminal', async ({ page: first, context, browserName }) => {
  const server = shellOf(browserName);
  // Nothing is missing for one: the key is confirmed, and this tab has the proof of the second factor.
  await shellTab(first, server);
  await context.route('http://elsewhere.example/**', (route) =>
    route.fulfill({
      contentType: 'text/html',
      body: `<!doctype html><title>Elsewhere</title><textarea autofocus></textarea>
<script>let n = 0; addEventListener('keydown', () => { if (++n === 5) location.href = '${TERMINAL_URL}${terminalPage(server)}'; });</script>`,
    }),
  );
  const page = await context.newPage();
  let sockets = 0;
  page.on('websocket', () => sockets++);
  await page.goto('http://elsewhere.example/');
  await page.locator('textarea').focus();
  await page.keyboard.type('echo typed for another site', { delay: 60 });
  await page.keyboard.press('Enter');
  await expect(openButton(page)).toBeVisible();
  await page.keyboard.type('echo typed for another site');
  await page.keyboard.press('Enter');
  await expect(page.getByTestId('terminal-login')).toContainText(`root on ${server.address}`);
  await page.waitForTimeout(1_000);
  expect(sockets).toBe(0);

  await openButton(page).click();
  await expect(screenOf(page)).toContainText(promptOf(server));
  await run(page, 'echo typed here', 'typed here');
  await expect(screenOf(page)).not.toContainText('another site');
  expect(sockets).toBe(1);
});

test('as many terminals as meshi allows, each in a tab of its own', async ({ page: first, context, browserName }) => {
  test.setTimeout(300_000);
  const server = shellOf(browserName);
  // More than the six connections that a browser has to one address without HTTP/2.
  const tabs = [await shellTab(first, server)];
  while (tabs.length < 10) {
    const tab = await context.newPage();
    await tab.goto(terminalPage(server));
    await toShell(tab, server);
    tabs.push(tab);
  }
  const oneMore = await context.newPage();
  await oneMore.goto(terminalPage(server));
  await openButton(oneMore).click();
  await expect(oneMore.getByTestId('terminal-stood')).toContainText('You have 10 terminals open. Close one.');
  for (const [i, tab] of tabs.entries()) {
    await tab.bringToFront();
    await run(tab, `echo this is ${i}`, `this is ${i}`);
  }
});

/** A way to meshi that can lose the connections of terminals: neither end hears of it, as with a balancer that forgets one. */
async function wayToMeshi(): Promise<{ url: string; lose: () => void; close: () => void }> {
  const terminals = new Set<{ lost: boolean }>();
  const sockets = new Set<net.Socket>();
  const listener = net.createServer((browser) => {
    const meshi = net.connect(TERMINAL_PORT, '127.0.0.1');
    const way = { lost: false };
    browser.on('data', (d) => {
      if (/^GET \S+\/terminal HTTP/.test(d.toString('latin1', 0, 300))) terminals.add(way);
      if (!way.lost) meshi.write(d);
    });
    meshi.on('data', (d) => {
      if (!way.lost) browser.write(d);
    });
    for (const [one, other] of [
      [browser, meshi],
      [meshi, browser],
    ] as const) {
      sockets.add(one);
      one.on('error', () => one.destroy());
      one.on('close', () => {
        sockets.delete(one);
        if (!way.lost) other.destroy();
      });
    }
  });
  await new Promise<void>((listening) => listener.listen(0, '127.0.0.1', listening));
  return {
    url: `http://127.0.0.1:${(listener.address() as net.AddressInfo).port}`,
    lose: () => terminals.forEach((way) => (way.lost = true)),
    close: () => {
      listener.close();
      sockets.forEach((s) => s.destroy());
    },
  };
}

test('a connection that is lost without a word: the page finds it, says so, and opens another one', async ({ browser, browserName }) => {
  const server = shellOf(browserName);
  const way = await wayToMeshi();
  const context = await browser.newContext({ baseURL: way.url });
  try {
    context.on('page', listen);
    const page = await context.newPage();
    const alice = aliceOf(browserName);
    await page.goto(terminalPage(server));
    await submitPassword(page, alice.name, alice.password);
    // The same meshi as at the other address: a code counts once for both.
    await submitCode(page, alice.secret!, TERMINAL_URL);
    await toShell(page, server);
    await run(page, 'echo before it', 'before it');
    way.lose();
    await page.keyboard.type('echo into nothing');
    await expect(page.getByTestId('terminal-unreachable')).toContainText('What you typed last may not have arrived.', { timeout: 40_000 });
    const end = page.getByTestId('terminal-end');
    await expect(end).toContainText('Nothing came from meshi any more, so this page gave the connection up.', { timeout: 40_000 });
    await expect(end).toContainText('What you typed last may not have arrived.');
    await expect(screenOf(page)).toContainText('before it');
    await end.getByRole('button', { name: 'Open again' }).click();
    await expect(end).toHaveCount(0);
    await expect(screenOf(page)).toContainText(promptOf(server));
    await expect(keysOf(page, server)).toBeFocused();
    await expect(screenOf(page)).not.toContainText('before it');
    await run(page, 'echo after it', 'after it');
    expect(complaints.get(page)).toEqual([]);
  } finally {
    await context.close();
    way.close();
  }
});

test.describe('on a phone', () => {
  /** A phone where the browser plays one, else a window of its size. */
  async function phone(browser: Browser, name: string): Promise<BrowserContext> {
    const device = { chromium: devices['Pixel 7'], webkit: devices['iPhone 14'] }[name];
    return browser.newContext({ ...(device ?? { viewport: PHONE, hasTouch: true }), baseURL: TERMINAL_URL });
  }

  /** Draws a finger over the terminal, by dy: only Chromium lets a test do that. */
  async function draw(page: Page, dy: number): Promise<void> {
    const box = (await page.getByTestId('terminal').boundingBox())!;
    const x = box.x + box.width / 2;
    const from = box.y + box.height / 2 - dy / 2;
    const device = await page.context().newCDPSession(page);
    await device.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x, y: from }] });
    for (let i = 1; i <= 20; i++) {
      await device.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: [{ x, y: from + (dy * i) / 20 }] });
    }
    await device.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
    await device.detach();
  }

  test('the page fits in both directions, and has the keys that a phone has not', async ({ browser, browserName }) => {
    const server = shellOf(browserName);
    const context = await phone(browser, browserName);
    context.on('page', listen);
    const page = await shellTab(await context.newPage(), server);
    const upright = page.viewportSize()!;
    // Upright and across, each with the screen keyboard open, which leaves about half of it.
    for (const size of [
      upright,
      { width: upright.width, height: 360 },
      { width: 740, height: 360 },
      { width: 740, height: 190 },
      upright,
    ]) {
      await page.setViewportSize(size);
      // Which server and which user this is, whole: the names of servers differ in their ends.
      const name = page.getByRole('heading', { name: server.title, exact: true });
      await expect(name).toBeInViewport({ ratio: 1 });
      expect(await name.evaluate((h) => h.scrollWidth <= h.clientWidth), `the name in ${size.width}x${size.height}`).toBe(true);
      const target = page.getByTestId('terminal-target');
      await expect(target).toBeInViewport({ ratio: 1 });
      expect((await target.boundingBox())!.height, `one line in ${size.width}x${size.height}`).toBeLessThan(25);
      await expect(page.getByRole('button', { name: 'End', exact: true })).toBeInViewport({ ratio: 1 });
      expect(await page.evaluate(() => [document.documentElement.scrollWidth <= window.innerWidth, document.documentElement.scrollHeight <= window.innerHeight])).toEqual([true, true]);
      await expect.poll(async () => (await page.getByTestId('terminal').boundingBox())!.height, { message: `height in ${size.width}x${size.height}` }).toBeGreaterThan(60);
    }
    if (browserName !== 'firefox') {
      const keys = page.getByRole('group', { name: 'Keys' });
      await run(page, 'echo up again', 'up again');
      await keys.getByRole('button', { name: 'Arrow up' }).tap();
      await expect(screenOf(page)).toContainText(new RegExp(`${promptOf(server)} echo up again\\s*$`));
      await expect(keysOf(page, server)).toBeFocused();
      await keys.getByRole('button', { name: 'Ctrl', exact: true }).tap();
      await page.keyboard.insertText('c');
      await expect(screenOf(page)).toContainText('^C');
      await keys.getByRole('button', { name: 'Tab', exact: true }).tap();
      await keys.getByRole('button', { name: 'Escape' }).tap();
    }
    if (browserName === 'chromium') {
      // A finger moves the text, and a key goes back to its end.
      await page.keyboard.press('Control+c');
      for (const n of ['one', 'two', 'three', 'four']) {
        await page.keyboard.type('help');
        await page.keyboard.press('Enter');
        await run(page, `echo help ${n}`, `help ${n}`);
      }
      const welcome = 'Welcome to a server that is not there.';
      await expect(screenOf(page)).not.toContainText(welcome);
      await expect(async () => {
        await draw(page, 300);
        await expect(screenOf(page)).toContainText(welcome, { timeout: 500 });
      }).toPass();
      await expect(screenOf(page)).not.toContainText('help four');
      await page.keyboard.type('echo');
      await expect(screenOf(page)).toContainText('help four');
      await expect(screenOf(page)).not.toContainText(welcome);
    }
    await page.getByRole('button', { name: 'End', exact: true }).click();
    await expect(page.getByTestId('terminal-end')).toBeInViewport();
    expect(complaints.get(page)).toEqual([]);
    await context.close();
  });
});

test('another host key is shown beside the known one, and opens only once somebody confirmed it', async ({ page: first, browserName }) => {
  const server = shellOf(browserName);
  const page = await shellTab(first, server);
  await run(page, 'rekey', 'another host key from now on');
  await page.keyboard.type('exit');
  await page.keyboard.press('Enter');
  await page.getByRole('button', { name: 'Open again' }).click();
  const why = page.getByTestId('terminal-stood');
  await expect(why).toContainText('The server shows another key than the one meshi knows.');
  const keys = [...((await why.getByTestId('host-keys').textContent()) ?? '').matchAll(/SHA256:[A-Za-z0-9+/]{43}/g)].map((m) => m[0]);
  expect(new Set(keys).size).toBe(2);
  await expect(why.getByRole('button', { name: 'Try again' })).toHaveCount(0);

  await why.getByRole('button', { name: 'Set login…' }).click();
  const login = page.getByRole('dialog').filter({ has: page.getByTestId('login-dialog') });
  await login.getByRole('radio', { name: "The account's key" }).check();
  await expect(login.getByTestId('server-key')).toContainText(keys[0]!);
  await login.getByRole('checkbox', { name: 'The server was reinstalled or replaced: trust this key' }).check();
  await login.getByRole('button', { name: 'Trust this key and log in' }).click();
  await expect(login).toHaveCount(0);

  await expect(page.getByTestId('terminal-key')).toContainText(keys[0]!);
  await expect(page.getByTestId('line-changed')).toContainText(keys[1]!);
  // The box stays within the form in a small window, or one that is made four times as large.
  const wide = page.viewportSize()!;
  await page.setViewportSize({ width: 320, height: 640 });
  const right = async (what: Locator) => (await what.boundingBox())!.x + (await what.boundingBox())!.width;
  expect(await right(page.getByTestId('terminal-key'))).toBeLessThanOrEqual((await right(askForm(page))) + 0.5);
  await page.setViewportSize(wide);
  await expect(tick(page)).not.toBeChecked();
  await tick(page).check();
  await openButton(page).click();
  await expect(screenOf(page)).toContainText(promptOf(server));
});

test('an operation that begins ends the terminal, and none opens before it is over', async ({ page: first, request, browserName }) => {
  test.setTimeout(420_000);
  // A server that no other test here needs: what is cancelled at the end takes some minutes to
  // clean up, since the server restarts for nobody. Another browser's may still be at it.
  const server = SHELL_WEB;
  const headers = bearer;
  const problem = async () => ((await (await request.get(hostAPI(server), { headers })).json()) as { ssh: { terminalProblem: string } }).ssh.terminalProblem;
  await expect.poll(problem, { timeout: 300_000 }).toBe('');
  const page = await shellTab(first, server, aliceOf(browserName));
  await run(page, 'echo before it', 'before it');

  // An install over what is on the disks, where everything may go. An install of another browser has looked at them.
  const { survey } = (await (await request.get(`${hostAPI(server)}/disks`, { headers })).json()) as { survey: object | null };
  const decision = { way: 'erase', allow: survey ? 'listed' : 'anything' };
  const plan = await request.post(`${hostAPI(server)}/disks/plan`, { headers, data: decision });
  expect(plan.status(), await plan.text()).toBe(200);
  const { hash, resourceVersion } = (await plan.json()) as { hash: string; resourceVersion: string };
  const saved = await request.put(`${hostAPI(server)}/disks/decision`, { headers, data: { ...decision, hash, resourceVersion, confirm: server.name } });
  expect(saved.status(), await saved.text()).toBe(200);
  const asked = await request.post(`${hostAPI(server)}/actions`, {
    headers,
    data: { action: 'install', confirm: server.name, params: { profile: 'ubuntu-24.04', hostname: server.title, decision: hash } },
  });
  expect(asked.status(), await asked.text()).toBe(202);
  const { operation } = (await asked.json()) as { operation: { id: string } };

  const end = page.getByTestId('terminal-end');
  await expect(end).toContainText('An install began on this server', { timeout: 60_000 });
  await expect(screenOf(page)).toContainText('before it');
  await end.getByRole('button', { name: 'Open again' }).click();
  await expect(page.getByTestId('terminal-blocked')).toContainText('is under way');
  await expect(page.getByTestId('terminal-blocked')).toContainText('This page goes on when it is over.');

  const cancelled = await request.delete(`${hostAPI(server)}/actions/${operation.id}`, { headers });
  expect(cancelled.status(), await cancelled.text()).toBe(202);
});
