// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { HostDetail } from '../../api/types';
import { historyEntry, ONE_STEP } from '../../test/fixtures';
import { createMockState, mutations, oneNamespaceState, takeUpOperation, VIEWER_TOKEN } from '../../test/mockApi';
import { renderApp } from '../../test/render';
import { server } from '../../test/server';

const ROBOT = '/hosts/default/robot-main-2345678';
const INSPECTED = '/hosts/default/robot-main-2345679';
const CLOUD = '/hosts/default/cloud-main-41000001';
const LAB_HOST = '/hosts/lab/robot-lab-777001';
const ROBOT_API = '/api/v1/hosts/default/robot-main-2345678';

/** The title of each host's page: the server's name, else the object's. */
const TITLES: Record<string, string> = {
  [ROBOT]: 'worker-07',
  [INSPECTED]: 'db-01',
  [CLOUD]: 'api-1',
  [LAB_HOST]: 'old-box',
};

async function openHost(path: string, opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path, ...opts });
  await screen.findByRole('heading', { level: 1, name: TITLES[path] });
  return r;
}

describe('host page', () => {
  it('shows the hardware, addresses, provider details and conditions', async () => {
    await openHost(INSPECTED);
    expect(screen.getByTestId('phase-badge')).toHaveTextContent('Maintenance');
    expect(screen.getByTestId('power-badge')).toHaveTextContent('power off');

    const hw = screen.getByTestId('hardware-panel');
    expect(within(hw).getByTestId('hardware-source')).toHaveTextContent('SSH inspection');
    expect(within(hw).getByText('Intel Core i9-13900')).toBeInTheDocument();
    expect(within(hw).getByText('24c / 32t')).toBeInTheDocument();
    expect(within(hw).getByText('128 GiB')).toBeInTheDocument();
    expect(within(hw).getByText('2 × 1.92 TB NVMe')).toBeInTheDocument();
    const disks = within(hw).getByRole('table', { name: 'Disks' });
    expect(within(disks).getAllByRole('row')).toHaveLength(3);
    expect(within(disks).getByText('EXAMPLE0002')).toBeInTheDocument();
    const nics = within(hw).getByRole('table', { name: 'Network interfaces' });
    expect(within(nics).getByText('02:00:00:00:00:01')).toBeInTheDocument();
    expect(within(nics).getByText('1 Gbit/s')).toBeInTheDocument();

    const overview = screen.getByTestId('overview-panel');
    expect(within(overview).getByText('192.0.2.18')).toBeInTheDocument();
    // The provider, in the header and the server's facts: the ISP's mark,
    // the ISP and its product.
    const providers = screen.getAllByTestId('provider-label');
    expect(providers).toHaveLength(2);
    for (const p of providers) {
      expect(p).toHaveTextContent('Hetzner Robot');
      expect(within(p).getByTestId('provider-mark')).toHaveTextContent('H');
    }
    expect(within(overview).getByTestId('provider-label')).toBeInTheDocument();
    expect(within(overview).getByRole('button', { name: 'Copy IPv4 address' })).toBeInTheDocument();
    expect(within(overview).getByText('2001:db8:10:8::/64')).toBeInTheDocument();

    expect(screen.getByText('SHA256:examplehostkeyfingerprint')).toBeInTheDocument();
    expect(screen.getByRole('table', { name: 'Conditions' })).toHaveTextContent('Listed');
    expect(screen.getByLabelText('Description')).toHaveValue('disk 2 replaced');
  });

  it("names the host by its server's name, with the object's name under it", async () => {
    await openHost(ROBOT);
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent(/^worker-07$/);
    const crumbs = screen.getByRole('navigation', { name: 'Breadcrumb' });
    expect(within(crumbs).getByText('worker-07')).toHaveAttribute('aria-current', 'page');
    expect(screen.getByTestId('host-object-name')).toHaveTextContent('robot-main-2345678');
    expect(screen.getByText('#2345678')).toBeInTheDocument();
  });

  it("names a host whose server's name is empty by the object's name, once", async () => {
    const state = createMockState();
    const h = state.hosts.find((x) => x.name === 'robot-lab-777001');
    if (!h) throw new Error('no robot-lab-777001 in the fixtures');
    h.serverName = '';
    renderApp({ path: LAB_HOST, state, signedInAs: 'alice' });
    expect(await screen.findByRole('heading', { level: 1, name: 'robot-lab-777001' })).toBeInTheDocument();
    expect(screen.getByRole('navigation', { name: 'Breadcrumb' })).toHaveTextContent('robot-lab-777001');
    expect(screen.queryByTestId('host-object-name')).not.toBeInTheDocument();
    expect(screen.getByText('#777001')).toBeInTheDocument();
  });

  it("shows the catalog's description lines and the provider's details", async () => {
    await openHost(ROBOT);
    expect(screen.getByTestId('hardware-source')).toHaveTextContent('catalog');
    expect(screen.getByTestId('hardware-description')).toHaveTextContent('64 GB DDR4 RAM');
    const details = screen.getByTestId('details-panel');
    expect(within(details).getByRole('region', { name: 'Contract' })).toHaveTextContent('Paid until');
    expect(within(details).getByText('2027-01-01')).toBeInTheDocument();
  });

  it('runs a refresh right away and shows the pending operation', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Refresh' }));
    expect(await screen.findByText('Refresh requested')).toBeInTheDocument();
    expect(screen.getByText('worker-07: the operation runs in the background.')).toBeInTheDocument();
    expect(mutations(state)).toEqual([{ method: 'POST', path: '/api/v1/hosts/default/robot-main-2345678/actions', body: { action: 'refresh' } }]);
    const op = await screen.findByTestId('last-operation');
    expect(op).toHaveAttribute('data-state', 'Pending');
    expect(within(op).getByTestId('operation-state')).toHaveTextContent('Refresh: Pending');
    // While it runs, no other operation can start.
    await waitFor(() => expect(screen.getByRole('button', { name: 'Reboot' })).toBeDisabled());
  });

  it('shows a requested operation as Pending until the host controller takes it up', async () => {
    // The API shows the request as the host's lastOperation from the start.
    const state = createMockState();
    const { user, queryClient } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Reboot' }));
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Reboot' }));
    await screen.findByText('Reboot requested');
    // The host is read again at once, and has the request.
    await waitFor(() => expect(state.requests.filter((r) => r.method === 'GET' && r.path === ROBOT_API).length).toBeGreaterThanOrEqual(2));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(screen.getByTestId('last-operation')).toHaveAttribute('data-state', 'Pending');
    expect(screen.getByTestId('operation-state')).toHaveTextContent('Reboot: Pending');
    expect(screen.getByRole('button', { name: 'Refresh' })).toBeDisabled();

    takeUpOperation(state, 'default', 'robot-main-2345678');
    await queryClient.invalidateQueries({ queryKey: ['host'] });
    await waitFor(() => expect(screen.getByTestId('last-operation')).toHaveAttribute('data-state', 'Running'));
    takeUpOperation(state, 'default', 'robot-main-2345678', 'Succeeded');
    await queryClient.invalidateQueries({ queryKey: ['host'] });
    await waitFor(() => expect(screen.getByTestId('last-operation')).toHaveAttribute('data-state', 'Succeeded'));
    expect(screen.getByRole('button', { name: 'Refresh' })).toBeEnabled();
  });

  it('keeps a requested operation while a read answers with the host from before the request', async () => {
    // A read under way when the request was made, or an API cache a
    // moment behind, still has the host without the request.
    const state = createMockState();
    let before: HostDetail | null = null;
    let readsFromBefore = 0;
    const { user, queryClient } = await openHost(ROBOT, {
      state,
      overrides: [
        http.get(`*${ROBOT_API}`, () => {
          if (!before) return undefined;
          readsFromBefore++;
          return HttpResponse.json(before);
        }),
      ],
    });
    before = structuredClone(state.hosts.find((h) => h.name === 'robot-main-2345678') ?? null);
    await user.click(screen.getByRole('button', { name: 'Refresh' }));
    await screen.findByText('Refresh requested');
    // The host is read again at once.
    await waitFor(() => expect(readsFromBefore).toBeGreaterThanOrEqual(1));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(screen.getByTestId('last-operation')).toHaveAttribute('data-state', 'Pending');
    expect(screen.getByRole('button', { name: 'Reboot' })).toBeDisabled();

    // Once a read has it, the API's word counts.
    before = null;
    takeUpOperation(state, 'default', 'robot-main-2345678', 'Succeeded');
    await queryClient.invalidateQueries({ queryKey: ['host'] });
    await waitFor(() => expect(screen.getByTestId('last-operation')).toHaveAttribute('data-state', 'Succeeded'));
  });

  it('shows an operation requested elsewhere as Pending, with the actions disabled', async () => {
    // In another tab, by another user or with kubectl: the API shows it.
    const state = createMockState();
    state.operationRequests['default/robot-main-2345678'] = {
      ...ONE_STEP,
      id: '0123456789abcdef',
      action: 'power-off',
      state: 'Pending',
      message: '',
      requestedBy: 'kubectl',
      requestedAt: '2026-12-12T10:00:00Z',
      startedAt: null,
      finishedAt: null,
    };
    await openHost(ROBOT, { state });
    expect(screen.getByTestId('last-operation')).toHaveAttribute('data-state', 'Pending');
    expect(screen.getByTestId('operation-state')).toHaveTextContent('Power off: Pending');
    expect(screen.getByRole('button', { name: 'Refresh' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Reboot' })).toBeDisabled();
  });

  it('asks before a reboot and sends it once confirmed', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Reboot' }));
    const dialog = screen.getByRole('dialog', { name: 'Reboot worker-07?' });
    expect(within(dialog).getByText(/restart \(ACPI\)/)).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(mutations(state)).toHaveLength(0);

    await user.click(screen.getByRole('button', { name: 'Reboot' }));
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Reboot' }));
    await waitFor(() => expect(mutations(state)).toHaveLength(1));
    expect(mutations(state)[0]?.body).toEqual({ action: 'reboot' });
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });

  it('puts the focus on Cancel, not on the power action, when its dialog opens', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Reboot' }));
    const dialog = screen.getByRole('dialog', { name: 'Reboot worker-07?' });
    expect(within(dialog).getByRole('button', { name: 'Cancel' })).toHaveFocus();
    // A second Enter, or a held one, closes the dialog instead of rebooting.
    await user.keyboard('{Enter}');
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(mutations(state)).toHaveLength(0);
  });

  it('shows a refused power action in its dialog, where the user can force it', async () => {
    const state = createMockState();
    const h = state.hosts.find((x) => x.name === 'robot-main-2345678');
    if (h) {
      h.consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'default', name: 'example-md-0-abcde' };
      h.phase = 'Claimed';
    }
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Reboot' }));
    const dialog = screen.getByRole('dialog', { name: 'Reboot worker-07?' });
    await user.click(within(dialog).getByRole('button', { name: 'Reboot' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(/is claimed by MeshiMachine default\/example-md-0-abcde; reboot needs force/);
    await user.click(within(dialog).getByRole('checkbox', { name: /Force it/ }));
    await user.click(within(dialog).getByRole('button', { name: 'Reboot' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(mutations(state).map((r) => r.body)).toEqual([{ action: 'reboot' }, { action: 'reboot', force: true }]);
  });

  it("needs the host's object name typed for a hard reset, and says so", async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'More actions' }));
    await user.click(screen.getByRole('menuitem', { name: 'Reset…' }));
    const dialog = screen.getByRole('dialog', { name: 'Reset worker-07?' });
    expect(dialog).toHaveTextContent("Type the host's object name robot-main-2345678 to confirm");
    expect(dialog).toHaveTextContent('Server #2345678 of account robot-main, host robot-main-2345678.');
    const confirm = within(dialog).getByRole('button', { name: 'Reset' });
    expect(confirm).toBeDisabled();
    // The title is not the name to type.
    await user.type(within(dialog).getByRole('textbox', { name: "Type the host's object name robot-main-2345678 to confirm" }), 'worker-07');
    expect(confirm).toBeDisabled();
    await user.clear(within(dialog).getByRole('textbox', { name: /to confirm/ }));
    await user.type(within(dialog).getByRole('textbox', { name: /to confirm/ }), 'robot-main-234567');
    expect(confirm).toBeDisabled();
    await user.type(within(dialog).getByRole('textbox', { name: /to confirm/ }), '8');
    expect(confirm).toBeEnabled();
    await user.click(confirm);
    await waitFor(() => expect(mutations(state)[0]?.body).toEqual({ action: 'reset' }));
  });

  it('offers a hard power off in the danger menu with a typed confirmation', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'More actions' }));
    await user.click(screen.getByRole('menuitem', { name: 'Power off (hard)…' }));
    const dialog = screen.getByRole('dialog', { name: 'Power off (hard) worker-07?' });
    await user.type(within(dialog).getByRole('textbox', { name: /to confirm/ }), 'robot-main-2345678{Enter}');
    await waitFor(() => expect(mutations(state)[0]?.body).toEqual({ action: 'power-off-hard' }));
  });

  it('shows a refused action with the API message', async () => {
    const { user } = await openHost(ROBOT, {
      overrides: [
        http.post('*/api/v1/hosts/:ns/:name/actions', () =>
          HttpResponse.json({ error: { code: 'conflict', message: 'meshiaccount default/robot-main is paused' } }, { status: 409 }),
        ),
      ],
    });
    await user.click(screen.getByRole('button', { name: 'Refresh' }));
    expect(await screen.findByText('Refresh was refused')).toBeInTheDocument();
    expect(screen.getByText('meshiaccount default/robot-main is paused')).toBeInTheDocument();
  });

  it('offers Inspect only when the account has inspection settings', async () => {
    await openHost(ROBOT);
    expect(screen.getByRole('button', { name: 'Inspect' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Power on' })).not.toBeInTheDocument();
  });

  it('hides Inspect without inspection settings and offers Power on for a host that is off', async () => {
    const state = createMockState();
    const h = state.hosts.find((x) => x.name === 'cloud-main-41000001');
    if (h) h.power = 'off';
    await openHost(CLOUD, { state });
    expect(screen.queryByRole('button', { name: 'Inspect' })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Power on' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Power off' })).not.toBeInTheDocument();
  });

  it('switches maintenance on', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    const sw = screen.getByRole('switch', { name: 'Maintenance' });
    expect(sw).toHaveAttribute('aria-checked', 'false');
    await user.click(sw);
    await waitFor(() => expect(screen.getByRole('switch', { name: 'Maintenance' })).toHaveAttribute('aria-checked', 'true'));
    expect(screen.getByTestId('phase-badge')).toHaveTextContent('Maintenance');
    expect(mutations(state)).toEqual([{ method: 'PATCH', path: '/api/v1/hosts/default/robot-main-2345678', body: { maintenance: true } }]);
  });

  it('saves the description', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.type(screen.getByLabelText('Description'), 'rack 4');
    await user.click(screen.getByRole('button', { name: 'Save description' }));
    expect(await screen.findByText('Description saved')).toBeInTheDocument();
    expect(mutations(state)[0]?.body).toEqual({ description: 'rack 4' });
  });

  it('deletes the host from the inventory and goes back to the list', async () => {
    const state = createMockState();
    const { user, router } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Delete from inventory' }));
    const dialog = screen.getByRole('dialog', { name: 'Delete worker-07 from the inventory?' });
    expect(within(dialog).getByText(/next sync adds it again/)).toBeInTheDocument();
    expect(dialog).toHaveTextContent("Type the host's object name robot-main-2345678 to confirm");
    await user.type(within(dialog).getByRole('textbox', { name: /to confirm/ }), 'robot-main-2345678');
    await user.click(within(dialog).getByRole('button', { name: 'Delete' }));
    await waitFor(() => expect(router.state.location.pathname).toBe('/'));
    expect(mutations(state)).toEqual([{ method: 'DELETE', path: '/api/v1/hosts/default/robot-main-2345678', body: undefined }]);
  });

  it('explains a 409 when the host was claimed meanwhile', async () => {
    const { user, router } = await openHost(ROBOT, {
      overrides: [
        http.delete('*/api/v1/hosts/:ns/:name', () =>
          HttpResponse.json(
            { error: { code: 'conflict', message: 'meshihost default/robot-main-2345678 is claimed by a machine' } },
            { status: 409 },
          ),
        ),
      ],
    });
    await user.click(screen.getByRole('button', { name: 'Delete from inventory' }));
    const dialog = screen.getByRole('dialog');
    await user.type(within(dialog).getByRole('textbox', { name: /to confirm/ }), 'robot-main-2345678');
    await user.click(within(dialog).getByRole('button', { name: 'Delete' }));
    expect(await screen.findByText('Could not delete the host')).toBeInTheDocument();
    expect(screen.getByText(/is claimed by a machine \(a claimed host stays\)/)).toBeInTheDocument();
    expect(router.state.location.pathname).toBe(ROBOT);
  });

  it('says when a host is not in the inventory', async () => {
    renderApp({ path: '/hosts/default/nothing-here' });
    expect(await screen.findByText('Host not found')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Back to the hosts' })).toBeInTheDocument();
  });

  it('says so when the host leaves the inventory while its page is open', async () => {
    const state = createMockState();
    const { queryClient } = await openHost(ROBOT, { state });
    // Another admin deletes it (or its account).
    state.hosts = state.hosts.filter((h) => h.name !== 'robot-main-2345678');
    await queryClient.invalidateQueries({ queryKey: ['host'] });
    expect(await screen.findByText('Host not found')).toBeInTheDocument();
    expect(screen.queryByRole('group', { name: 'Host actions' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Save labels' })).not.toBeInTheDocument();
  });

  it('keeps showing the host with a warning when it cannot be read again', async () => {
    const { queryClient } = await openHost(ROBOT);
    server.use(
      http.get('*/api/v1/hosts/:ns/:name', () =>
        HttpResponse.json({ error: { code: 'unavailable', message: 'the Kubernetes API is not reachable' } }, { status: 503 }),
      ),
    );
    await queryClient.invalidateQueries({ queryKey: ['host'] });
    expect(await screen.findByText(/Could not read the host again/)).toBeInTheDocument();
    expect(screen.getByText(/the Kubernetes API is not reachable/)).toBeInTheDocument();
    expect(screen.getByRole('heading', { level: 1, name: 'worker-07' })).toBeInTheDocument();
  });

  it('announces the state of the last operation, not its ticking time', async () => {
    const state = createMockState();
    const h = state.hosts.find((x) => x.name === 'robot-main-2345678');
    if (h) {
      h.lastOperation = {
        ...ONE_STEP,
        id: 'abc',
        action: 'reboot',
        state: 'Running',
        message: '',
        requestedBy: 'admin',
        requestedAt: '2026-12-12T10:01:00Z',
        startedAt: '2026-12-12T10:01:01Z',
        finishedAt: null,
      };
    }
    await openHost(ROBOT, { state });
    const strip = screen.getByTestId('last-operation');
    expect(strip).not.toHaveAttribute('aria-live');
    const regions = strip.querySelectorAll('[aria-live]');
    expect(regions).toHaveLength(1);
    expect(regions[0]?.querySelector('time')).toBeNull();
    expect(regions[0]).toHaveTextContent('Reboot: Running');
  });

  it('shows a viewer the host without any control', async () => {
    await openHost(ROBOT, { token: VIEWER_TOKEN });
    expect(screen.queryByRole('group', { name: 'Host actions' })).not.toBeInTheDocument();
    expect(screen.getByRole('switch', { name: 'Maintenance' })).toBeDisabled();
    expect(screen.queryByRole('textbox', { name: 'New label key' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete from inventory' })).not.toBeInTheDocument();
    expect(screen.getAllByText('read-only').length).toBeGreaterThan(0);
  });

  it('shows a running operation with its state and disables actions', async () => {
    const state = createMockState();
    const h = state.hosts.find((x) => x.name === 'robot-main-2345678');
    if (h) {
      h.lastOperation = {
        ...ONE_STEP,
        id: 'abc',
        action: 'reboot',
        state: 'Running',
        message: '',
        requestedBy: 'admin',
        requestedAt: '2026-12-12T10:01:00Z',
        startedAt: '2026-12-12T10:01:01Z',
        finishedAt: null,
      };
    }
    await openHost(ROBOT, { state });
    expect(screen.getByTestId('last-operation')).toHaveAttribute('data-state', 'Running');
    expect(screen.getByTestId('operation-state')).toHaveTextContent('Reboot: Running');
    expect(screen.getByRole('button', { name: 'Refresh' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'More actions' })).toBeDisabled();
  });

  it('shows Benihime at the rack while an inspection runs', async () => {
    const state = createMockState();
    const h = state.hosts.find((x) => x.name === 'robot-main-2345679');
    if (h) {
      h.lastOperation = {
        ...ONE_STEP,
        id: 'def',
        action: 'inspect',
        state: 'Running',
        message: '',
        requestedBy: 'admin',
        requestedAt: '2026-12-12T10:01:00Z',
        startedAt: '2026-12-12T10:01:01Z',
        finishedAt: null,
      };
    }
    await openHost(INSPECTED, { state });
    expect(screen.getByText(/logged in over SSH, reads the hardware and looks at the disks/)).toBeInTheDocument();
    expect(document.querySelector('[data-mood="inspecting"]')).not.toBeNull();
  });

  it('shows a failed operation with its message', async () => {
    const state = createMockState();
    const h = state.hosts.find((x) => x.name === 'robot-main-2345678');
    if (h) {
      h.lastOperation = {
        ...ONE_STEP,
        id: 'abc',
        action: 'power-off',
        state: 'Failed',
        message: 'robot: 409 server is locked',
        requestedBy: 'admin',
        requestedAt: '2026-12-12T10:01:00Z',
        startedAt: '2026-12-12T10:01:01Z',
        finishedAt: '2026-12-12T10:01:04Z',
      };
    }
    await openHost(ROBOT, { state });
    const op = screen.getByTestId('last-operation');
    expect(op).toHaveTextContent('Power off: Failed');
    expect(op).toHaveTextContent('robot: 409 server is locked');
    expect(op).toHaveTextContent('took 3s');
  });
});

describe('host page with permissions per namespace', () => {
  it("gives an operator a lab host's operations, maintenance and labels, not its deletion", async () => {
    const state = createMockState();
    const { user } = await openHost(LAB_HOST, { state, signedInAs: 'otto' });
    const actions = screen.getByRole('group', { name: 'Host actions' });
    expect(within(actions).getByRole('button', { name: 'Refresh' })).toBeEnabled();
    expect(within(actions).getByRole('button', { name: 'Reboot' })).toBeEnabled();
    expect(screen.getByRole('textbox', { name: 'New label key' })).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Description' })).not.toHaveAttribute('readonly');
    expect(screen.queryByRole('button', { name: 'Delete from inventory' })).not.toBeInTheDocument();
    const title = screen.getByRole('heading', { level: 1, name: 'old-box' }).parentElement as HTMLElement;
    expect(within(title).queryByText('read-only')).not.toBeInTheDocument();

    const maintenance = screen.getByRole('switch', { name: 'Maintenance' });
    expect(maintenance).toBeEnabled();
    await user.click(maintenance);
    expect(await screen.findByText('Maintenance on')).toBeInTheDocument();
    expect(mutations(state)).toEqual([{ method: 'PATCH', path: '/api/v1/hosts/lab/robot-lab-777001', body: { maintenance: true } }]);
  });

  it('shows the same operator a host of a namespace where they only read, without controls', async () => {
    await openHost(ROBOT, { signedInAs: 'otto' });
    expect(screen.queryByRole('group', { name: 'Host actions' })).not.toBeInTheDocument();
    expect(screen.getByRole('switch', { name: 'Maintenance' })).toBeDisabled();
    expect(screen.getByRole('textbox', { name: 'Description' })).toHaveAttribute('readonly');
    expect(screen.queryByRole('textbox', { name: 'New label key' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete from inventory' })).not.toBeInTheDocument();
    // The badge beside the host's name, whatever the top bar shows.
    const title = screen.getByRole('heading', { level: 1, name: 'worker-07' }).parentElement as HTMLElement;
    expect(within(title).getByText('read-only')).toHaveAttribute('title', 'You may not change hosts in namespace default');
  });

  it('disables power actions on a claimed host without hosts.force, saying why, and keeps Refresh', async () => {
    const state = createMockState();
    const h = state.hosts.find((x) => x.name === 'robot-lab-777001');
    if (h) {
      h.consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'lab', name: 'lab-md-0-abcde' };
      h.phase = 'Claimed';
    }
    const { user } = await openHost(LAB_HOST, { state, signedInAs: 'otto' });
    const actions = screen.getByRole('group', { name: 'Host actions' });
    const reboot = within(actions).getByRole('button', { name: 'Reboot' });
    expect(reboot).toBeDisabled();
    expect(reboot).toHaveAttribute(
      'title',
      'Claimed by MeshiMachine lab/lab-md-0-abcde: power actions need force, and force needs the permission hosts.force',
    );
    expect(within(actions).getByRole('button', { name: 'More actions' })).toBeDisabled();
    await user.click(within(actions).getByRole('button', { name: 'Refresh' }));
    await waitFor(() =>
      expect(mutations(state)).toEqual([
        { method: 'POST', path: '/api/v1/hosts/lab/robot-lab-777001/actions', body: { action: 'refresh' } },
      ]),
    );
  });

  it('gives an admin of all namespaces deletion and force', async () => {
    const state = createMockState();
    const h = state.hosts.find((x) => x.name === 'robot-lab-777001');
    if (h) {
      h.consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1beta2', kind: 'MeshiMachine', namespace: 'lab', name: 'lab-md-0-abcde' };
      h.phase = 'Claimed';
    }
    const { user } = await openHost(LAB_HOST, { state, signedInAs: 'alice' });
    expect(screen.getByRole('button', { name: 'Delete from inventory' })).toBeInTheDocument();
    await user.click(within(screen.getByRole('group', { name: 'Host actions' })).getByRole('button', { name: 'Reboot' }));
    const dialog = screen.getByRole('dialog', { name: 'Reboot old-box?' });
    expect(within(dialog).getByRole('checkbox', { name: /Force it/ })).toBeInTheDocument();
  });

  it('shows a person who is a viewer everywhere no control on any host', async () => {
    for (const path of [ROBOT, LAB_HOST]) {
      const { unmount } = await openHost(path, { signedInAs: 'bob' });
      expect(screen.queryByRole('group', { name: 'Host actions' })).not.toBeInTheDocument();
      expect(screen.getByRole('switch', { name: 'Maintenance' })).toBeDisabled();
      expect(screen.queryByRole('textbox', { name: 'New label key' })).not.toBeInTheDocument();
      expect(screen.queryByRole('button', { name: 'Delete from inventory' })).not.toBeInTheDocument();
      expect(screen.getAllByText('read-only').length).toBeGreaterThan(0);
      unmount();
    }
  });
});

describe('host page with one namespace in use', () => {
  it('keeps the namespace in its address but leaves it out of the breadcrumb, the links and the details', async () => {
    const { router } = await openHost(ROBOT, { state: oneNamespaceState() });
    expect(router.state.location.pathname).toBe(ROBOT);
    const crumbs = screen.getByRole('navigation', { name: 'Breadcrumb' });
    expect(crumbs).toHaveTextContent(/^Hostsworker-07$/);
    expect(within(crumbs).queryByText('default')).not.toBeInTheDocument();
    for (const link of screen.getAllByRole('link', { name: 'robot-main' })) {
      expect(link).toHaveAttribute('href', '/?account=robot-main');
    }
    const overview = screen.getByTestId('overview-panel');
    expect(within(overview).queryByText('Namespace')).not.toBeInTheDocument();
  });

  it('shows the namespace with several in use', async () => {
    await openHost(ROBOT);
    expect(screen.getByRole('navigation', { name: 'Breadcrumb' })).toHaveTextContent(/^Hostsdefaultworker-07$/);
    for (const link of screen.getAllByRole('link', { name: 'robot-main' })) {
      expect(link).toHaveAttribute('href', '/?namespace=default&account=robot-main');
    }
    expect(within(screen.getByTestId('overview-panel')).getByText('Namespace')).toBeInTheDocument();
  });

  it('says a host is gone by its name alone', async () => {
    renderApp({ path: '/hosts/default/robot-main-9999999', state: oneNamespaceState() });
    expect(await screen.findByText('robot-main-9999999 is not in the inventory (any more).')).toBeInTheDocument();
  });
});

describe('archiving a host', () => {
  const LEGACY = '/hosts/default/robot-main-2345601';
  const LEGACY_API = '/api/v1/hosts/default/robot-main-2345601';

  async function openLegacy(opts: Parameters<typeof renderApp>[0] = {}) {
    const r = renderApp({ path: LEGACY, ...opts });
    await screen.findByRole('heading', { level: 1, name: 'legacy-01' });
    return r;
  }

  it('archives a host with a reason, warning that the ISP may still bill it', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(within(screen.getByTestId('archive-panel')).getByRole('button', { name: 'Archive…' }));
    const dialog = screen.getByRole('dialog', { name: 'Archive worker-07?' });
    expect(within(dialog).getByTestId('archive-still-billed')).toHaveTextContent('(€39.00/mo)');
    await user.type(within(dialog).getByRole('textbox', { name: /Reason/ }), 'Replaced by worker-12');
    await user.click(within(dialog).getByRole('button', { name: 'Archive' }));
    await screen.findByText('Host archived');
    const banner = await screen.findByTestId('archived-banner');
    expect(within(banner).getByTestId('archive-reason')).toHaveTextContent('Replaced by worker-12');
    expect(banner).toHaveTextContent('by token:admin');
    expect(banner).toHaveTextContent('The ISP still lists the server.');
    expect(screen.getByTestId('phase-badge')).toHaveTextContent('Archived');
    expect(screen.queryByRole('group', { name: 'Host actions' })).not.toBeInTheDocument();
    expect(screen.queryByTestId('archive-panel')).not.toBeInTheDocument();
    expect(screen.getAllByTestId('history-entry')[0]).toHaveAttribute('data-type', 'Archived');
    expect(mutations(state)).toEqual([{ method: 'POST', path: `${ROBOT_API}/archive`, body: { reason: 'Replaced by worker-12' } }]);
  });

  it('reads the host again until its history tells of the archive', async () => {
    const state = createMockState();
    // As the real API: the answer has the archive; the host controller
    // writes the history entry a moment later.
    const overrides = [
      http.post(`*${ROBOT_API}/archive`, () => {
        const h = state.hosts.find((x) => x.name === 'robot-main-2345678');
        if (!h) throw new Error('no robot-main-2345678 in the mock state');
        const at = '2026-12-15T10:00:00Z';
        h.archive = { reason: '', archivedBy: 'token:admin', archivedAt: at, price: h.price, since: h.since, sinceSource: h.sinceSource };
        h.phase = 'Archived';
        const answer: HostDetail = { ...structuredClone(h) };
        h.history = [...h.history, historyEntry({ time: at, type: 'Archived', by: 'token:admin' })];
        return HttpResponse.json(answer);
      }),
    ];
    const { user } = await openHost(ROBOT, { state, overrides });
    await user.click(screen.getByRole('button', { name: 'Archive…' }));
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Archive' }));
    await screen.findByTestId('archived-banner');
    expect(screen.queryAllByTestId('history-entry').filter((e) => e.dataset.type === 'Archived')).toHaveLength(0);
    await waitFor(() => expect(screen.getAllByTestId('history-entry')[0]).toHaveAttribute('data-type', 'Archived'), { timeout: 4000 });
  });

  it('gives no billing warning for a server the ISP no longer lists or has cancelled', async () => {
    const state = createMockState();
    const robot = state.hosts.find((h) => h.name === 'robot-main-2345678');
    if (robot) robot.providerStatus = 'cancelled';
    for (const path of [LAB_HOST, ROBOT]) {
      const { user, unmount } = await openHost(path, { state });
      await user.click(screen.getByRole('button', { name: 'Archive…' }));
      expect(screen.getByRole('dialog')).toBeInTheDocument();
      expect(screen.queryByTestId('archive-still-billed')).not.toBeInTheDocument();
      unmount();
    }
  });

  it('keeps a reason over 1024 characters from the API, and shows its refusal', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Archive…' }));
    const dialog = screen.getByRole('dialog', { name: 'Archive worker-07?' });
    const reason = within(dialog).getByRole('textbox', { name: /Reason/ });
    await user.click(reason);
    await user.paste('x'.repeat(1025));
    expect(within(dialog).getByText(/1025 of 1024 characters/)).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Archive' }));
    expect(within(dialog).getByText('At most 1024 characters')).toBeInTheDocument();
    expect(mutations(state)).toEqual([]);

    server.use(
      http.post(`*${ROBOT_API}/archive`, () =>
        HttpResponse.json({ error: { code: 'conflict', message: 'meshihost default/robot-main-2345678 is claimed by MeshiMachine default/m-1; a claimed host cannot be archived' } }, { status: 409 }),
      ),
    );
    await user.clear(reason);
    await user.click(within(dialog).getByRole('button', { name: 'Archive' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('a claimed host cannot be archived');
  });

  it('cannot archive a claimed host or one with an operation under way', async () => {
    const state = createMockState();
    const robot = state.hosts.find((h) => h.name === 'robot-main-2345678');
    if (!robot) throw new Error('no robot-main-2345678 in the fixtures');
    robot.consumer = { apiVersion: 'infrastructure.cluster.x-k8s.io/v1alpha1', kind: 'MeshiMachine', namespace: 'default', name: 'example-md-0-abcde' };
    robot.phase = 'Claimed';
    const { unmount } = await openHost(ROBOT, { state });
    expect(screen.getByRole('button', { name: 'Archive…' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Archive…' })).toHaveAttribute('title', 'A claimed host cannot be archived');
    unmount();

    robot.consumer = null;
    robot.phase = 'Available';
    robot.lastOperation = { ...ONE_STEP, id: 'op-1', action: 'reboot', state: 'Running', requestedBy: 'token:admin', requestedAt: '2026-12-15T08:00:00Z', startedAt: '2026-12-15T08:00:01Z', finishedAt: null, message: '' };
    await openHost(ROBOT, { state });
    expect(screen.getByRole('button', { name: 'Archive…' })).toBeDisabled();
  });

  it('shows an archived host with its archive, history and Restore, without actions or maintenance', async () => {
    await openLegacy();
    const crumbs = screen.getByRole('navigation', { name: 'Breadcrumb' });
    expect(within(crumbs).getByRole('link', { name: 'Archive' })).toHaveAttribute('href', '/archive');
    expect(screen.getByTestId('phase-badge')).toHaveTextContent('Archived');
    const banner = screen.getByTestId('archived-banner');
    expect(within(banner).getByTestId('archive-reason')).toHaveTextContent('Cancelled at the ISP; the term ends this month');
    expect(banner).toHaveTextContent('by token:admin');
    expect(banner).toHaveTextContent('The ISP still lists the server (cancelled).');
    expect(banner).toHaveTextContent('When archived: €49.00/mo, came Mar 1, 2024');
    expect(within(banner).getByRole('button', { name: 'Restore legacy-01 (robot-main-2345601)' })).toBeEnabled();
    expect(screen.queryByRole('group', { name: 'Host actions' })).not.toBeInTheDocument();
    expect(screen.queryByTestId('archive-panel')).not.toBeInTheDocument();
    expect(screen.getByRole('switch', { name: 'Maintenance' })).toBeDisabled();
    expect(screen.getByText('Does not apply to an archived host.')).toBeInTheDocument();

    // Newest first; a failed operation says who asked and why it failed.
    const entries = within(screen.getByTestId('history-panel')).getAllByTestId('history-entry');
    expect(entries.map((e) => e.dataset.type)).toEqual(['Archived', 'Operation', 'Phase', 'Discovered']);
    expect(entries[1]).toHaveTextContent('Power off failed, asked by user:alice');
    expect(entries[1]).toHaveTextContent('the provider refused the request');
    expect(entries[0]).toHaveTextContent('Archived by token:admin');
  });

  it('restores an archived host', async () => {
    const state = createMockState();
    const { user } = await openLegacy({ state });
    await user.click(screen.getByRole('button', { name: 'Restore legacy-01 (robot-main-2345601)' }));
    await screen.findByText('Host restored');
    await waitFor(() => expect(screen.queryByTestId('archived-banner')).not.toBeInTheDocument());
    // The button is gone: the focus goes to the title.
    await waitFor(() => expect(screen.getByRole('heading', { level: 1, name: 'legacy-01' })).toHaveFocus());
    expect(screen.getByTestId('phase-badge')).toHaveTextContent('Available');
    expect(screen.getByTestId('archive-panel')).toBeInTheDocument();
    expect(screen.getByRole('group', { name: 'Host actions' })).toBeInTheDocument();
    expect(screen.getAllByTestId('history-entry')[0]).toHaveAttribute('data-type', 'Restored');
    expect(mutations(state)).toEqual([{ method: 'DELETE', path: `${LEGACY_API}/archive`, body: undefined }]);
  });

  it('shows a viewer an archived host without Restore', async () => {
    await openLegacy({ token: VIEWER_TOKEN });
    expect(screen.getByTestId('archived-banner')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /Restore/ })).not.toBeInTheDocument();
  });

  it('says when the account of an archived host was deleted, and offers no restore', async () => {
    const state = createMockState();
    state.accounts = state.accounts.filter((a) => a.name !== 'robot-main');
    await openLegacy({ state });
    expect(screen.getAllByTestId('account-deleted').length).toBeGreaterThan(0);
    expect(screen.queryByRole('link', { name: 'robot-main' })).not.toBeInTheDocument();
    const banner = screen.getByTestId('archived-banner');
    // Nothing lists the server any more: what the last listing said is all there is.
    expect(banner).not.toHaveTextContent('The ISP still lists the server');
    expect(banner).toHaveTextContent('Its account was deleted: the server was last listed Dec 12, 2026');
    const restore = within(banner).getByRole('button', { name: /^Restore legacy-01/ });
    expect(restore).toBeDisabled();
    expect(restore).toHaveAttribute('title', 'Its account was deleted: add the account again to restore the host');
  });

  it('moves the focus to the banner after archiving', async () => {
    const state = createMockState();
    const { user } = await openHost(ROBOT, { state });
    await user.click(screen.getByRole('button', { name: 'Archive…' }));
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Archive' }));
    await screen.findByText('Host archived');
    await waitFor(() => expect(screen.getByTestId('archived-banner')).toHaveFocus());
  });

  it('goes back to the archive after deleting an archived host', async () => {
    const state = createMockState();
    const { user, router } = await openLegacy({ state });
    await user.click(screen.getByRole('button', { name: 'Delete from inventory' }));
    const dialog = screen.getByRole('dialog');
    await user.type(within(dialog).getByRole('textbox'), 'robot-main-2345601');
    await user.click(within(dialog).getByRole('button', { name: 'Delete' }));
    await screen.findByText('Host deleted from the inventory');
    await waitFor(() => expect(router.state.location.pathname).toBe('/archive'));
  });

  it('shows the latest ten history entries until asked for all', async () => {
    const state = createMockState();
    const legacy = state.hosts.find((h) => h.name === 'robot-main-2345601');
    if (!legacy) throw new Error('no robot-main-2345601 in the fixtures');
    legacy.history = Array.from({ length: 12 }, (_, i) =>
      historyEntry({ time: `2026-12-0${(i % 9) + 1}T0${i % 10}:00:00Z`, type: i % 2 ? 'Phase' : 'Missing', phase: i % 2 ? 'Available' : '' }),
    );
    const { user } = await openLegacy({ state });
    expect(screen.getAllByTestId('history-entry')).toHaveLength(10);
    await user.click(screen.getByRole('button', { name: 'Show all 12' }));
    expect(screen.getAllByTestId('history-entry')).toHaveLength(12);
  });
});
