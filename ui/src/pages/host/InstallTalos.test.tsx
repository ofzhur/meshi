// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { onlineManager, type QueryClient } from '@tanstack/react-query';
import { screen, waitFor, within } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { describe, expect, it, onTestFinished } from 'vitest';
import type { DiskPlanRequest, DiskUse, HostDetail, HostDisks, HostInstall, InstallCheck, MachineConfigFacts, OSProfile } from '../../api/types';
import { TALOS_DOCS } from '../../lib/profiles';
import { installEntry, looked } from '../../test/fixtures';
import { createMockState, takeUpOperation, type MockState } from '../../test/mockApi';
import { apiError } from '../../test/mockAuth';
import { mockDecision, mockPlan, noteDisks } from '../../test/mockDisks';
import { KEY_A, sshOf } from '../../test/mockTerminal';
import { renderApp } from '../../test/render';

const ROBOT = 'robot-main-2345678';
const KEY = `default/${ROBOT}`;
const ACTIONS = `/api/v1/hosts/${KEY}/actions`;
const [NVME0, NVME1, HDD] = ['d4405e864f0', 'd4187e1379f', 'dca709b3269'];

/** A word that stands in every file of these tests, as a cluster's secrets do. */
const SECRET = 'planted.machine-token-0815';
/** A machine configuration of a worker, with more at its end. */
const fileOf = (more = '', type = 'worker') => `version: v1alpha1
machine:
  type: ${type}
  token: ${SECRET}
cluster:
  clusterName: example
  controlPlane:
    endpoint: https://203.0.113.10:6443
${more}`;
/** One that sets up the network itself, and does not name the server's address. */
const OWN_NETWORK = fileOf('  network:\n    interfaces:\n      - addresses: [198.51.100.7/24]\n');

const hostOf = (state: MockState): HostDetail => state.hosts.find((h) => h.name === ROBOT) as HostDetail;

/** The robot host after a look at its disks; with a wish, anna decided so. */
function stateOf(server: Parameters<typeof looked>[0] = 'empty', wish?: DiskPlanRequest): MockState {
  const state = createMockState();
  const h = hostOf(state);
  const { summary, answer } = looked(server);
  h.disks = summary;
  const kept: HostDisks = { ...answer, host: ROBOT, resourceVersion: '1' };
  state.disks[KEY] = kept;
  if (wish) kept.decision = { ...mockDecision(mockPlan(h, kept, wish), wish, 'user:anna', false, ''), survey: kept.survey?.hash ?? '' };
  noteDisks(h, kept);
  return state;
}

/** Disk by disk: one for the new system, this for the other of its pair, and the one with the data stays. */
const apart = (other: DiskUse): DiskPlanRequest => ({
  way: 'disks',
  allow: 'listed',
  disks: [
    { key: NVME0, use: 'system' },
    { key: NVME1, use: other },
    { key: HDD, use: 'leave' },
  ],
});

/** The host whose disks look empty, with so many of the disks that the look saw. */
function emptyWith(disks: number): MockState {
  const state = stateOf('empty');
  const survey = state.disks[KEY]!.survey!;
  survey.disks = Array.from({ length: disks }, (_, i) => ({ ...survey.disks[0]!, key: `d${i}`, kind: 'nvme' as const, readOnly: false }));
  return state;
}

const field = () => screen.getByRole<HTMLTextAreaElement>('textbox', { name: 'Machine configuration' });
const hostname = () => screen.getByLabelText('Host name of the new system');
const network = () => screen.queryByRole('checkbox', { name: 'The network in this file is right as it is' });
const next = () => screen.getByRole('button', { name: 'Next' });
const page = () => screen.getByTestId('install-dialog').getAttribute('data-page');

/** A file to choose, whose size and reading are as the test says. */
function chosenFile(text: string, { size = text.length, read = () => Promise.resolve(text) }: { size?: number; read?: () => Promise<string> } = {}): File {
  const file = new File([text], 'worker.yaml');
  // jsdom's File does not read itself
  Object.defineProperties(file, { text: { value: read }, size: { value: size } });
  return file;
}

/** What the page scrolled to since the last call, by the text of each; jsdom does not scroll. */
function scrolls(): () => string[] {
  const seen: string[] = [];
  Element.prototype.scrollIntoView = function (this: Element) {
    seen.push(this.textContent);
  };
  onTestFinished(() => void delete (Element.prototype as { scrollIntoView?: unknown }).scrollIntoView);
  return () => seen.splice(0);
}

/** Opens the install dialog from the menu, and goes on from the disks to the system. */
async function toSystem(state: MockState, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: `/hosts/default/${ROBOT}`, state, ...opts });
  const more = await screen.findByRole('button', { name: 'More actions' });
  await waitFor(() => expect(state.requests.some((q) => q.path === '/api/v1/accounts?namespace=default')).toBe(true));
  await r.user.click(more);
  await r.user.click(screen.getByRole('menuitem', { name: 'Install OS…' }));
  await screen.findByRole('dialog', { name: 'Install an operating system on worker-07' });
  await r.user.click(await screen.findByRole('button', { name: 'Next' }));
  await waitFor(() => expect(page()).toBe('system'));
  return r;
}

async function pick(user: UserEvent, profile: string) {
  expect(await screen.findByRole('radio', { name: profile })).toBeEnabled();
  await user.click(screen.getByRole('radio', { name: profile }));
}

/** Replaces the file in the field. */
async function give(user: UserEvent, text: string) {
  await user.clear(field());
  await user.click(field());
  await user.paste(text);
}

/** The second page with talos-1.15 and a file, before Next. */
async function withFile(state: MockState, text = fileOf(), opts: Parameters<typeof renderApp>[0] = {}) {
  const r = await toSystem(state, opts);
  await pick(r.user, 'talos-1.15');
  await give(r.user, text);
  return r;
}

const toConfirm = async (user: UserEvent) => {
  await user.click(next());
  return within(await screen.findByRole('dialog', { name: 'Install Talos 1.15 on worker-07' }));
};

async function installNow(user: UserEvent, label = 'Install') {
  await user.type(screen.getByLabelText(`Type ${ROBOT} to confirm`), ROBOT);
  await user.click(screen.getByRole('button', { name: label }));
}

const checks = (state: MockState) => state.requests.filter((r) => r.path === `${ACTIONS}?dryRun=true`).map((r) => r.body as Record<string, unknown>);
const installs = (state: MockState) => state.requests.filter((r) => r.path === ACTIONS).map((r) => r.body as Record<string, unknown>);

/** Answers the check, or the install itself, with this; everything else is the mock API's. */
const answering = (what: 'check' | 'install', answer: () => Response | Promise<Response>) =>
  http.post(`*${ACTIONS}`, ({ request }) => ((new URL(request.url).searchParams.get('dryRun') === 'true') === (what === 'check') ? answer() : undefined));

/** Whether anything the queries and mutations keep holds a text. */
const cached = (qc: QueryClient, text: string) =>
  JSON.stringify([
    qc.getQueryCache().getAll().map((q) => q.state),
    qc.getMutationCache().getAll().map((m) => m.state),
  ]).includes(text);

/** Whether the file is anywhere where it outlasts the dialog. */
const keptSomewhere = (qc: QueryClient) =>
  cached(qc, SECRET) || [localStorage, sessionStorage].some((s) => JSON.stringify(s).includes(SECRET)) || window.location.href.includes(SECRET);

describe('the machine configuration', () => {
  it('is asked for where the system is Talos, and by no other', async () => {
    const state = stateOf();
    const { user } = await toSystem(state);
    await pick(user, 'debian-13');
    expect(screen.queryByRole('textbox', { name: 'Machine configuration' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Choose a file…' })).not.toBeInTheDocument();

    await pick(user, 'talos-1.15');
    expect(field()).toHaveAttribute('rows', '6');
    expect(field()).toHaveAttribute('spellcheck', 'false');
    expect(field()).toHaveAttribute('autocomplete', 'off');
    expect(field()).toHaveAccessibleDescription("The file for this machine, with the cluster's secrets. meshi deletes it when the installation ends.");
    expect(network()).not.toBeInTheDocument();

    // what was typed for Talos goes with no other system
    await give(user, fileOf());
    await pick(user, 'debian-13');
    expect(screen.queryByRole('textbox', { name: 'Machine configuration' })).not.toBeInTheDocument();
    await user.click(next());
    const last = within(await screen.findByRole('dialog', { name: 'Install Debian 13 on worker-07' }));
    expect(last.getByTestId('install-steps')).toHaveTextContent('Debian 13 is installed, and the server starts it.');
    expect(last.getByTestId('install-steps')).not.toHaveTextContent(/one disk|other disks|worker/);
    await installNow(user);
    await waitFor(() => expect(installs(state)).toHaveLength(1));
    expect(checks(state)).toEqual([]);
    expect(installs(state)[0]).toEqual({
      action: 'install',
      confirm: ROBOT,
      params: { profile: 'debian-13', profileSource: 'published', hostname: 'worker-07' },
    });
  });

  it('is required: Next says so without a request', async () => {
    const state = stateOf();
    const { user } = await toSystem(state);
    await pick(user, 'talos-1.15');
    await user.click(next());
    expect(field()).toHaveAccessibleDescription('is required');
    expect(field()).toBeInvalid();
    expect(checks(state)).toEqual([]);
    await give(user, fileOf());
    expect(field()).not.toBeInvalid();
  });

  it('is checked before the last page, never with the name to confirm, and goes with the install', async () => {
    const state = stateOf();
    const { user } = await withFile(state);
    await toConfirm(user);
    const params = { profile: 'talos-1.15', profileSource: 'published', hostname: 'worker-07' };
    expect(checks(state)).toEqual([{ action: 'install', params, machineConfig: fileOf() }]);
    expect(installs(state)).toEqual([]);
    await installNow(user);
    expect(await screen.findByText('Install requested')).toBeInTheDocument();
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(installs(state)).toEqual([{ action: 'install', confirm: ROBOT, params, machineConfig: fileOf() }]);
  });

  it('comes from a file too, unless that is far too large', async () => {
    const state = stateOf();
    const { user } = await toSystem(state);
    await pick(user, 'talos-1.15');
    const input = screen.getByTestId<HTMLInputElement>('machine-config-file');
    expect(input).toHaveAttribute('accept', '.yaml,.yml');
    let opened = 0;
    input.addEventListener('click', () => opened++);
    await user.click(screen.getByRole('button', { name: 'Choose a file…' }));
    expect(opened).toBe(1);

    await user.upload(input, chosenFile(fileOf(), { size: 900 * 1024 + 1 }));
    expect(field()).toHaveAccessibleDescription('This file has more than 900 KiB: a machine configuration has a few.');
    expect(field()).toHaveValue('');
    await user.upload(input, chosenFile(fileOf(), { size: 900 * 1024 }));
    await waitFor(() => expect(field()).toHaveValue(fileOf()));
    expect(field()).not.toBeInvalid();
    // the browser keeps no path of it, and the same file can be chosen again
    expect(input).toHaveValue('');
  });

  it('takes no file that was read too slowly: another was chosen since, or the last page speaks of the one before', async () => {
    const state = stateOf();
    const { user } = await withFile(state);
    const input = screen.getByTestId<HTMLInputElement>('machine-config-file');
    const slow = () => {
      let done!: (text: string) => void;
      let fail!: (err: Error) => void;
      const read = () =>
        new Promise<string>((resolve, reject) => {
          done = resolve;
          fail = reject;
        });
      return { file: chosenFile('', { read }), done: (text: string) => done(text), fail: () => fail(new Error('gone')) };
    };
    const [one, two, three] = [slow(), slow(), slow()];
    await user.upload(input, one.file);
    await user.upload(input, chosenFile(fileOf('', 'controlplane')));
    await waitFor(() => expect(field()).toHaveValue(fileOf('', 'controlplane')));
    one.done('kind: Config');
    await user.upload(input, two.file);
    await user.upload(input, three.file);
    two.fail();
    const last = await toConfirm(user);
    expect(last.getByTestId('install-steps')).toHaveTextContent('as a control plane of the cluster');
    three.done(fileOf());
    await installNow(user);
    await screen.findByText('Install requested');
    expect(installs(state)[0]).toMatchObject({ machineConfig: fileOf('', 'controlplane') });
  });

  it("shows ump's sentence about the file at the field, whole, and keeps the page", async () => {
    const state = stateOf();
    const { user } = await withFile(state, 'apiVersion: v1\nkind: Config\n');
    await user.click(next());
    await waitFor(() => expect(field()).toBeInvalid());
    expect(field()).toHaveAccessibleDescription(
      'the machine configuration is not complete: no document has version: v1alpha1 and machine, and Talos would wait in its maintenance mode for one that has',
    );
    expect(page()).toBe('system');
    expect(screen.queryByTestId('install-refused')).not.toBeInTheDocument();
    expect(network()).not.toBeInTheDocument();
    await give(user, fileOf());
    expect(field()).not.toBeInvalid();
    await toConfirm(user);
  });

  it('asks whether its network is right only where meshi doubts it, and again for another file', async () => {
    const state = stateOf();
    const { user } = await withFile(state, OWN_NETWORK);
    expect(network()).not.toBeInTheDocument();
    await user.click(next());
    await waitFor(() => expect(network()).toBeInTheDocument());
    expect(network()).not.toBeChecked();
    expect(field()).toHaveAccessibleDescription(/^the machine configuration sets up the network itself and does not name 192\.0\.2\.17: the server may not come back\./);

    await user.click(network()!);
    expect(field()).not.toBeInvalid();
    await toConfirm(user);
    expect(checks(state).map((c) => (c.params as Record<string, string>).networkFromConfig)).toEqual([undefined, 'true']);
    await installNow(user);
    await waitFor(() => expect(installs(state)).toHaveLength(1));
    expect(installs(state)[0]).toMatchObject({ params: { networkFromConfig: 'true' }, machineConfig: OWN_NETWORK });
  });

  it('takes back what was said about the network of the file before', async () => {
    const state = stateOf();
    const { user } = await withFile(state, OWN_NETWORK);
    await user.click(next());
    await waitFor(() => expect(network()).toBeInTheDocument());
    await user.click(network()!);
    await give(user, OWN_NETWORK.replace('198.51.100.7', '198.51.100.8'));
    expect(network()).not.toBeInTheDocument();
    await user.click(next());
    await waitFor(() => expect(network()).toBeInTheDocument());
    expect(network()).not.toBeChecked();
    expect(checks(state).every((c) => !('networkFromConfig' in (c.params as object)))).toBe(true);
  });

  it('says a conflict of the host names at the host name, and one about the profile at the profile', async () => {
    const state = stateOf();
    const { user } = await withFile(state, fileOf('  network:\n    hostname: web-02\n'));
    await user.click(next());
    await waitFor(() => expect(hostname()).toBeInvalid());
    expect(hostname()).toHaveAccessibleDescription(
      'the machine configuration names the host "web-02", and the request "worker-07": change one of them; each machine of a cluster needs a name of its own',
    );
    expect(field()).not.toBeInvalid();
    await user.clear(hostname());
    await user.type(hostname(), 'web-02');
    expect(hostname()).not.toBeInvalid();
    await toConfirm(user);
  });

  it('says at the profile what is wrong with it', async () => {
    const state = stateOf();
    const why = "ump's storage is read over http, and Talos needs https; params: are fine";
    const { user } = await withFile(state, fileOf(), { overrides: [answering('check', () => apiError(422, 'invalid', `params.profile: ${why}`))] });
    await user.click(next());
    expect(await screen.findByTestId('install-profile-problem')).toHaveTextContent(`talos-1.15 cannot be installed: ${why}`);
    expect(page()).toBe('system');
    expect(field()).not.toBeInvalid();
    await pick(user, 'debian-13');
    expect(screen.queryByTestId('install-profile-problem')).not.toBeInTheDocument();
  });

  it('goes to what was refused, once: Next has not kept the focus, and another alert stands above', async () => {
    const state = stateOf();
    // meshi read the storage before, and cannot now
    state.profiles.catalogue.error = "ump's storage does not answer: timeout";
    const scrolled = scrolls();
    let refusal = '';
    let status = 422;
    const { user } = await withFile(state, '', { overrides: [answering('check', () => apiError(status, 'invalid', refusal))] });
    expect(screen.getByText("ump's storage does not answer: timeout")).toBeInTheDocument();
    await user.click(next());
    expect(field()).toHaveFocus();
    expect(scrolled()).toEqual(['is required']);

    await give(user, fileOf());
    const refusedWith = async (text: string, code = 422) => {
      [refusal, status] = [text, code];
      await user.click(next());
      await waitFor(() => expect(scrolled()).toEqual([expect.stringContaining(text.replace(/^[a-zA-Z.]+: /, ''))]));
    };
    await refusedWith('machineConfig: machine.type is not there');
    expect(field()).toHaveFocus();
    await refusedWith('params.networkFromConfig: the network does not name 192.0.2.17');
    expect(field()).toHaveFocus();
    await refusedWith('params.hostname: the machine configuration names another host');
    expect(hostname()).toHaveFocus();
    await refusedWith('params.profile: its image is not there');
    expect(screen.getByTestId('install-profile-problem')).toHaveFocus();
    for (const code of [500, 409]) {
      await refusedWith('meshi cannot say', code);
      expect(screen.getByTestId('install-refused')).toHaveFocus();
    }
    // whoever types on is left alone, also while the red box stands
    await user.type(field(), 'abc');
    await user.type(hostname(), 'x');
    expect(screen.getByTestId('install-refused')).toBeInTheDocument();
    expect(scrolled()).toEqual([]);
  });

  it('offers to look again after a conflict, and says anything else without that', async () => {
    const state = stateOf('data', apart('system'));
    let broken = false;
    const { user } = await withFile(state, fileOf(), {
      overrides: [
        http.post(`*${ACTIONS}`, () => (broken ? apiError(422, 'invalid', "action: install needs the account's SSH key: meshi arms the rescue system with it") : undefined)),
      ],
    });
    await user.click(next());
    const refused = await screen.findByTestId('install-refused');
    expect(refused).toHaveTextContent('Talos takes one disk, and the decision about the disks of worker-07 gives it 2: decide again');
    broken = true;
    await user.click(next());
    await waitFor(() => expect(screen.getByTestId('install-refused')).toHaveTextContent("action: install needs the account's SSH key"));
    expect(within(screen.getByTestId('install-refused')).queryByRole('button')).not.toBeInTheDocument();
    broken = false;
    await user.click(next());
    await user.click(await within(await screen.findByTestId('install-refused')).findByRole('button', { name: 'Look again' }));
    expect(page()).toBe('disks');
    expect(screen.queryByTestId('install-refused')).not.toBeInTheDocument();
  });

  it('leaves what meshi refused for Talos behind where another system is chosen', async () => {
    const state = stateOf('data', apart('system'));
    const { user } = await withFile(state);
    await user.click(next());
    await screen.findByTestId('install-refused');
    await pick(user, 'debian-13');
    await user.click(next());
    await screen.findByRole('dialog', { name: 'Install Debian 13 on worker-07' });
    expect(screen.queryByTestId('install-refused')).not.toBeInTheDocument();
    await installNow(user, 'Erase 2 disks and install');
    await screen.findByText('Install requested');
    expect(installs(state)[0]).not.toHaveProperty('machineConfig');
  });

  it('shows Checking… meanwhile, and an answer to what was changed since counts for nothing', async () => {
    const state = stateOf();
    const answers: (() => void)[] = [];
    const facts: InstallCheck = { machineConfig: { type: 'worker', cluster: 'example', endpoint: '', volumes: false } };
    const { user } = await withFile(state, fileOf(), {
      overrides: [answering('check', () => new Promise<Response>((done) => answers.push(() => done(HttpResponse.json(facts)))))],
    });
    await user.click(next());
    expect(await screen.findByRole('button', { name: 'Checking…' })).toBeDisabled();
    await waitFor(() => expect(answers).toHaveLength(1));
    await user.type(hostname(), 'x');
    expect(next()).toBeEnabled();
    answers[0]!();
    await user.click(next());
    await waitFor(() => expect(answers).toHaveLength(2));
    // the first answer came before the second question, and did not turn the page
    expect(page()).toBe('system');
    answers[1]!();
    await screen.findByRole('dialog', { name: 'Install Talos 1.15 on worker-07' });
  });

  it('is kept nowhere: not after a check, a change, a refusal, on close or once the install was asked for', async () => {
    const state = stateOf();
    const { user, queryClient } = await withFile(state, 'kind: Config\ntoken: ' + SECRET);
    await user.click(next());
    await waitFor(() => expect(field()).toBeInvalid());
    await user.type(field(), ' ');
    await waitFor(() => expect(keptSomewhere(queryClient)).toBe(false));

    await give(user, fileOf());
    await toConfirm(user);
    await waitFor(() => expect(keptSomewhere(queryClient)).toBe(false));
    await user.click(screen.getByRole('button', { name: 'Close' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(keptSomewhere(queryClient)).toBe(false);
    expect(document.body.innerHTML).not.toContain(SECRET);

    await user.click(screen.getByRole('button', { name: 'More actions' }));
    await user.click(screen.getByRole('menuitem', { name: 'Install OS…' }));
    await user.click(await screen.findByRole('button', { name: 'Next' }));
    await pick(user, 'talos-1.15');
    expect(field()).toHaveValue('');
    // refused and closed: a request that failed is not kept either
    await give(user, 'kind: Config\ntoken: ' + SECRET);
    await user.click(next());
    await waitFor(() => expect(field()).toBeInvalid());
    await user.click(screen.getByRole('button', { name: 'Close' }));
    await waitFor(() => expect(keptSomewhere(queryClient)).toBe(false));

    await user.click(screen.getByRole('button', { name: 'More actions' }));
    await user.click(screen.getByRole('menuitem', { name: 'Install OS…' }));
    await user.click(await screen.findByRole('button', { name: 'Next' }));
    await pick(user, 'talos-1.15');
    await give(user, fileOf());
    await toConfirm(user);
    await installNow(user);
    await screen.findByText('Install requested');
    await waitFor(() => expect(keptSomewhere(queryClient)).toBe(false));
    expect(document.body.innerHTML).not.toContain(SECRET);
  });

  it.each([
    ['the dialog is closed', async (user: UserEvent) => user.click(screen.getByRole('button', { name: 'Close' }))],
    ['the file is changed', async (user: UserEvent) => user.clear(field())],
    ['another system is chosen', async (user: UserEvent) => pick(user, 'debian-13')],
    ['somebody goes back', async (user: UserEvent) => user.click(screen.getByRole('button', { name: 'Back' }))],
  ])('is not kept by a check without an answer, once %s', async (_, leave) => {
    const ended: string[] = [];
    const hangs = http.post(`*${ACTIONS}`, ({ request }) => {
      request.signal.addEventListener('abort', () => ended.push(new URL(request.url).search));
      return new Promise<Response>(() => {});
    });
    const { user, queryClient } = await withFile(stateOf(), fileOf(), { overrides: [hangs] });
    await user.click(next());
    await screen.findByRole('button', { name: 'Checking…' });
    expect(cached(queryClient, SECRET)).toBe(true);
    await leave(user);
    await waitFor(() => expect(cached(queryClient, SECRET)).toBe(false));
    expect(queryClient.getMutationCache().getAll()).toEqual([]);
    expect(ended).toEqual(['?dryRun=true']);
  });

  it('does not wait for a network with the check, and says that meshi cannot be reached', async () => {
    const state = stateOf();
    const { user, queryClient } = await withFile(state, fileOf(), { overrides: [answering('check', () => HttpResponse.error())] });
    onTestFinished(() => onlineManager.setOnline(true));
    onlineManager.setOnline(false);
    await user.click(next());
    expect(await screen.findByTestId('install-refused')).toHaveTextContent('cannot reach the meshi API');
    expect(next()).toBeEnabled();
    await user.click(screen.getByRole('button', { name: 'Close' }));
    await waitFor(() => expect(cached(queryClient, SECRET)).toBe(false));
  });

  it('goes with the install that was checked, also where nobody can read the profiles any more', async () => {
    const state = stateOf();
    const { user, queryClient } = await withFile(state, OWN_NETWORK);
    await user.click(next());
    await waitFor(() => expect(network()).toBeInTheDocument());
    await user.click(network()!);
    await toConfirm(user);
    Object.assign(state.profiles.catalogue, { profiles: [], error: "ump's storage does not answer: timeout" });
    await queryClient.invalidateQueries();
    // the title has only the profile's name left
    await screen.findByRole('dialog', { name: 'Install talos-1.15 on worker-07' });
    expect(screen.getByTestId('install-steps')).toHaveTextContent('as a worker of the cluster "example"');
    await installNow(user);
    await waitFor(() => expect(installs(state)).toHaveLength(1));
    expect(installs(state)[0]).toMatchObject({ machineConfig: OWN_NETWORK, params: { networkFromConfig: 'true' } });
  });

  it('is asked for by the last page where nobody knew that the profile is one of Talos', async () => {
    const state = stateOf();
    const web = state.profiles.own.find((p) => p.name === 'web') as OSProfile;
    Object.assign(web, { yaml: 'os: talos-1.15\n', os: '', family: '' });
    const { user } = await toSystem(state);
    await pick(user, 'web');
    expect(screen.queryByRole('textbox', { name: 'Machine configuration' })).not.toBeInTheDocument();
    await user.click(next());
    await screen.findByRole('dialog', { name: 'Install web on worker-07' });
    await installNow(user);

    await waitFor(() => expect(page()).toBe('system'));
    expect(field()).toHaveFocus();
    expect(field()).toHaveAccessibleDescription(/^is required: Talos needs a machine configuration/);
    expect(screen.getByRole('radio', { name: 'web' })).toBeChecked();
    expect(state.operationRequests[KEY]).toBeUndefined();
    await give(user, fileOf());
    await user.click(next());
    const last = within(await screen.findByRole('dialog', { name: 'Install web on worker-07' }));
    expect(last.getByTestId('install-steps')).toHaveTextContent('web is installed on one disk, as a worker of the cluster "example"');
    // the name typed before confirmed another page
    expect(last.getByLabelText(`Type ${ROBOT} to confirm`)).toHaveValue('');
    await installNow(user);
    await screen.findByText('Install requested');
    expect(installs(state)[1]).toMatchObject({ machineConfig: fileOf(), params: { profile: 'web', profileSource: 'own' } });
  });

  it('says on the last page that it could not be stored, and keeps the page', async () => {
    const state = stateOf();
    const why = 'the machine configuration could not be stored, and the install was cancelled: ask again';
    const { user } = await withFile(state, fileOf(), { overrides: [answering('install', () => apiError(500, 'internal', why))] });
    await toConfirm(user);
    await installNow(user);
    expect(await screen.findByText(why)).toBeInTheDocument();
    expect(page()).toBe('confirm');
    expect(screen.queryByTestId('install-refused')).not.toBeInTheDocument();
  });
});

describe('what the last page says of Talos', () => {
  const facts = (over: Partial<MachineConfigFacts> = {}): MachineConfigFacts => ({ type: 'worker', cluster: 'example', endpoint: 'https://203.0.113.10:6443', volumes: false, ...over });
  const ERASED = 'Its other disks are erased.';
  const VOLUMES = 'The file gives Talos volumes of its own: when it starts, it may take space on the other disks, also on one that stays.';

  /** The sentence about the installation, with what stands below it. */
  async function sentence(state: MockState, machineConfig: MachineConfigFacts) {
    const { user, unmount } = await withFile(state, fileOf(), { overrides: [answering('check', () => HttpResponse.json({ machineConfig } satisfies InstallCheck))] });
    const last = await toConfirm(user);
    const li = within(last.getByTestId('install-steps')).getAllByRole('listitem').at(-1)!;
    const out = { text: li.textContent, bdi: [...li.querySelectorAll('bdi')].map((b) => b.textContent) };
    unmount();
    return out;
  }

  it('names the kind of machine, its cluster and where that answers, as far as the file does', async () => {
    const at = 'Talos 1.15 is installed on one disk, as a';
    expect(await sentence(emptyWith(1), facts())).toEqual({
      text: `${at} worker of the cluster "example" at https://203.0.113.10:6443, and the server starts it.`,
      bdi: ['Talos 1.15', 'example', 'https://203.0.113.10:6443'],
    });
    expect((await sentence(emptyWith(1), facts({ type: 'controlplane' }))).text).toBe(
      `${at} control plane of the cluster "example" at https://203.0.113.10:6443, and the server starts it.`,
    );
    expect((await sentence(emptyWith(1), facts({ cluster: '' }))).text).toBe(`${at} worker of the cluster at https://203.0.113.10:6443, and the server starts it.`);
    expect((await sentence(emptyWith(1), facts({ endpoint: '' }))).text).toBe(`${at} worker of the cluster "example", and the server starts it.`);
    expect((await sentence(emptyWith(1), facts({ cluster: '', endpoint: '' }))).text).toBe(`${at} worker, and the server starts it.`);
  });

  it('says that the other disks are erased, where there are any and nobody decided disk by disk', async () => {
    const end = /, and the server starts it\.(.*)$/;
    const below = async (state: MockState, over: Partial<MachineConfigFacts> = {}) => end.exec((await sentence(state, facts(over))).text)?.[1];
    expect(await below(emptyWith(2))).toBe(ERASED);
    expect(await below(emptyWith(1))).toBe('');
    expect(await below(stateOf('data', { way: 'erase', allow: 'listed', volumes: [] }))).toBe(ERASED);
    expect(await below(stateOf('data', apart('erase')))).toBe('');
    // volumes of the file's own, whatever was decided, unless there is one disk only
    expect(await below(stateOf('data', apart('erase')), { volumes: true })).toBe(VOLUMES);
    expect(await below(emptyWith(2), { volumes: true })).toBe(ERASED + VOLUMES);
    expect(await below(emptyWith(1), { volumes: true })).toBe('');
  }, 20_000);
});

describe('a server with Talos', () => {
  const NOTE = 'the new system is written completely, but meshi did not see it run: look at it with talosctl, install again, or release';
  const ID = '7q2t9k3x1m5a8';

  /** The robot host on which an install of Talos ended, held by it. */
  function endedState(message: string, over: Partial<HostInstall> = {}): MockState {
    const state = stateOf('data', { way: 'erase', allow: 'listed', volumes: [] });
    const h = hostOf(state);
    const at = '2026-12-30T20:52:00Z';
    const failed = over.state === 'Failed';
    h.lastOperation = {
      id: ID,
      action: 'install',
      state: failed ? 'Failed' : 'Succeeded',
      message,
      requestedBy: 'user:anna',
      requestedAt: at,
      startedAt: at,
      finishedAt: at,
      step: '',
      stepIndex: 0,
      stepCount: 0,
      progress: '',
      cleanup: false,
    };
    h.installs = [installEntry({ operationID: ID, profile: 'talos-1.15', hostname: 'web-01', system: failed ? '' : 'Talos (v1.15.0)', admin: '', message, ...over })];
    h.hold = { reason: 'Install', operationID: ID, by: 'user:anna', at, note: '' };
    h.phase = 'Held';
    return state;
  }

  it('ends as installed: how to go on, what nobody could look at, and no way in over SSH', async () => {
    const state = stateOf('data', apart('erase'));
    const h = hostOf(state);
    h.ssh = sshOf({ address: h.ipv4 });
    h.inspection = { lastInspected: '2026-12-29T08:00:00Z', hostKey: KEY_A, lastError: '' };
    const { user, queryClient } = await withFile(state);
    // inspected before
    expect(within(screen.getByTestId('inspection-panel')).getByText('Host key')).toBeInTheDocument();
    expect(within(screen.getByTestId('inspection-panel')).getByText('ssh command')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /talosctl/ })).not.toBeInTheDocument();
    await toConfirm(user);
    await installNow(user, 'Erase 2 disks and install');
    await screen.findByText('Install requested');
    takeUpOperation(state, 'default', ROBOT, 'Succeeded');
    await queryClient.invalidateQueries();

    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Talos 1.15 is installed.');
    expect(await screen.findByTestId('install-afterwards')).toHaveTextContent(/^Talos has no SSH: nobody could look whether what was to stay is there\.$/);
    const link = within(within(screen.getByTestId('installs-panel')).getByTestId('install-entry')).getByRole('link', { name: 'How to go on with talosctl' });
    expect(link).toHaveAttribute('href', TALOS_DOCS);
    expect(TALOS_DOCS).toBe('https://ump.zhurko.de/docs/talos/');
    const panel = within(screen.getByTestId('inspection-panel'));
    expect(panel.getByText('Talos has no SSH. Acquire through rescue… restarts the server and looks at it there.')).toBeInTheDocument();
    expect(panel.getByText('Last inspected')).toBeInTheDocument();
    expect(panel.queryByText('Host key')).not.toBeInTheDocument();
    expect(panel.queryByText('ssh command')).not.toBeInTheDocument();
  });

  it('says the same of one that nobody ever inspected', async () => {
    const state = endedState('Talos (v1.15.0) is installed as web-01. Held until someone releases it');
    const h = hostOf(state);
    h.inspection = null;
    h.inspectionConfigured = false;
    h.ssh = sshOf({ address: h.ipv4, terminalProblem: 'no-ssh', hostKey: '' });
    renderApp({ path: `/hosts/default/${ROBOT}`, state });
    const panel = within(await screen.findByTestId('inspection-panel'));
    expect(panel.getByText('Talos has no SSH. Acquire through rescue… restarts the server and looks at it there.')).toBeInTheDocument();
    expect(panel.queryByText(/inspection settings|Not inspected yet|ssh command/)).not.toBeInTheDocument();
  });

  it('links to talosctl from an entry of Talos only, and not from one that failed', async () => {
    const state = endedState('Talos (v1.15.0) is installed as web-01. Held until someone releases it');
    const h = hostOf(state);
    h.installs = [installEntry({ operationID: 'op-1' }), installEntry({ operationID: 'op-2', state: 'Failed', profile: 'talos-1.15', system: '' }), ...h.installs];
    renderApp({ path: `/hosts/default/${ROBOT}`, state });
    const entries = within(await screen.findByTestId('installs-panel')).getAllByTestId('install-entry');
    expect(entries.map((e) => within(e).queryAllByRole('link').length)).toEqual([1, 0, 0]);
  });

  it.each([
    ['', NOTE],
    [' in the rescue system still', `${NOTE}; the server stays in the rescue system: a reset starts the new system`],
    [' with the file still in its memory', `${NOTE}; the machine configuration may still be in the memory of the rescue system of worker-07: restart it`],
  ])('nobody saw it run%s: Install again… fills in what the entry has, and asks for the file again; or Release…', async (_, note) => {
    const message = `verify of install failed: nothing answers on port 50000; cleanup: done; ${note}`;
    const state = endedState(message, { state: 'Failed' });
    const { user } = renderApp({ path: `/hosts/default/${ROBOT}`, state });
    expect(await screen.findByTestId('install-end-heading')).toHaveTextContent('Written, but meshi did not see the new system run.');
    const end = within(screen.getByTestId('install-end'));
    expect(end.queryByRole('button', { name: 'Look at it and decide again' })).not.toBeInTheDocument();
    expect(end.getByRole('button', { name: 'Release…' })).toBeEnabled();
    const again = end.getByRole('button', { name: 'Install again…' });
    await waitFor(() => expect(again).toBeEnabled());
    await user.click(again);
    await user.click(await screen.findByRole('button', { name: 'Next' }));
    expect(await screen.findByRole('radio', { name: 'talos-1.15' })).toBeChecked();
    expect(hostname()).toHaveValue('web-01');
    expect(field()).toHaveValue('');
    expect(field()).not.toBeInvalid();
  });
});
