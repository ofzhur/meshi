// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import type { HostDetail, Operation, PermissionMap, Session } from '../../api/types';
import { isCancellable, stepText, stepsActive } from '../../lib/status';
import { ONE_STEP } from '../../test/fixtures';
import { createMockState, mutations, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';

const ROBOT = '/hosts/default/robot-main-2345678';
const ROBOT_API = '/api/v1/hosts/default/robot-main-2345678';
const ID = '5555555555555555';

/** An operation of several steps at its second step of five; no action has several steps yet, so the tests make one. */
function steps(over: Partial<Operation> = {}): Operation {
  return {
    id: ID,
    action: 'refresh',
    state: 'Running',
    message: '',
    requestedBy: 'user:alice',
    requestedAt: '2026-12-12T09:59:00Z',
    startedAt: '2026-12-12T10:00:00Z',
    finishedAt: null,
    step: 'copy',
    stepIndex: 2,
    stepCount: 5,
    progress: 'copied 3 of 9 parts',
    cleanup: false,
    ...over,
  };
}

/** A request that waits for the host controller, as the API shows it. */
function pending(action: Operation['action']): Operation {
  return { ...ONE_STEP, id: ID, action, state: 'Pending', message: '', requestedBy: 'user:alice', requestedAt: '2026-12-12T09:59:00Z', startedAt: null, finishedAt: null };
}

/** The mock state with op as robot-main-2345678's lastOperation, and its request in the annotation unless it is gone. */
function stateWith(op: Operation | null, request: Operation | null): MockState {
  const state = createMockState();
  const h = state.hosts.find((x) => x.name === 'robot-main-2345678') as HostDetail;
  h.lastOperation = op;
  if (request) state.operationRequests['default/robot-main-2345678'] = request;
  return state;
}

/** GET /api/v1/session for the admin token, answering these permissions instead of the token's. */
function sessionWith(permissions: PermissionMap) {
  return http.get('*/api/v1/session', () =>
    HttpResponse.json<Session>({
      principal: { name: 'token:admin', kind: 'Token', method: 'token', mfa: false, authTime: null },
      session: null,
      permissions,
      roles: [],
    }),
  );
}

async function openRobot(opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: ROBOT, ...opts });
  await screen.findByRole('heading', { level: 1, name: 'worker-07' });
  return r;
}

describe('operation steps', () => {
  it('says where an operation is', () => {
    expect(stepText(steps())).toBe('step 2 of 5: copy');
    expect(stepText(steps({ cleanup: true, step: 'disarm', stepIndex: 1, stepCount: 2 }))).toBe('cleaning up, 1 of 2: disarm');
    expect(stepText(steps({ stepIndex: 0 }))).toBe('step copy');
    expect(stepText(steps({ state: 'Failed' }))).toBe('');
    expect(stepText(pending('reboot'))).toBe('');
    expect(stepsActive(steps())).toBe(true);
    expect(stepsActive({ ...steps(), ...ONE_STEP })).toBe(false);
    expect(isCancellable(pending('reboot'))).toBe(true);
    expect(isCancellable(steps())).toBe(true);
    expect(isCancellable(steps({ cleanup: true }))).toBe(false);
    expect(isCancellable({ ...steps(), ...ONE_STEP })).toBe(false);
    expect(isCancellable(steps({ state: 'Succeeded' }))).toBe(false);
    expect(isCancellable(null)).toBe(false);
  });

  it('shows the step and the progress of an operation of several steps', async () => {
    await openRobot({ state: stateWith(steps(), pending('refresh')) });
    const strip = screen.getByTestId('last-operation');
    expect(within(strip).getByTestId('operation-step')).toHaveTextContent('step 2 of 5: copy');
    expect(within(strip).getByTestId('operation-progress')).toHaveTextContent('copied 3 of 9 parts');
    expect(within(strip).getByRole('button', { name: 'Cancel…' })).toBeInTheDocument();
    // A request of the same ID is the operation itself: it is not shown again as Pending.
    expect(strip).toHaveAttribute('data-state', 'Running');
  });

  it('shows a cleanup, which cannot be cancelled', async () => {
    const op = steps({ step: 'disarm', stepIndex: 1, stepCount: 2, cleanup: true, progress: 'disarm failed: timeout; it runs again in 1m0s' });
    await openRobot({ state: stateWith(op, null) });
    const strip = screen.getByTestId('last-operation');
    expect(within(strip).getByTestId('operation-step')).toHaveTextContent('cleaning up, 1 of 2: disarm');
    expect(within(strip).getByTestId('operation-progress')).toHaveTextContent('it runs again in 1m0s');
    expect(within(strip).queryByRole('button', { name: 'Cancel…' })).not.toBeInTheDocument();
  });

  it('cancels an operation of several steps after saying what happens', async () => {
    const state = stateWith(steps(), pending('refresh'));
    const { user } = await openRobot({ state });
    await user.click(screen.getByRole('button', { name: 'Cancel…' }));
    const dialog = screen.getByRole('dialog', { name: 'Cancel Refresh?' });
    expect(dialog).toHaveTextContent('Refresh stops after its current step (copy) and runs its cleanup');
    expect(dialog).toHaveTextContent('the cleanup cannot be cancelled');
    await user.click(within(dialog).getByRole('button', { name: 'Cancel operation' }));
    expect(await screen.findByText('Refresh cancelled')).toBeInTheDocument();
    expect(mutations(state)).toEqual([{ method: 'DELETE', path: `${ROBOT_API}/actions/${ID}`, body: undefined }]);
    // As the host controller then: it cleans up.
    const strip = screen.getByTestId('last-operation');
    await waitFor(() => expect(within(strip).getByTestId('operation-step')).toHaveTextContent('cleaning up, 1 of 1: cleanup'));
    expect(within(strip).queryByRole('button', { name: 'Cancel…' })).not.toBeInTheDocument();
  });

  it('withdraws a request that waits', async () => {
    const state = stateWith(null, pending('reboot'));
    const { user } = await openRobot({ state });
    const strip = screen.getByTestId('last-operation');
    expect(strip).toHaveAttribute('data-state', 'Pending');
    await user.click(within(strip).getByRole('button', { name: 'Cancel…' }));
    const dialog = screen.getByRole('dialog', { name: 'Withdraw the Reboot request?' });
    expect(dialog).toHaveTextContent('The request is withdrawn before meshi runs it');
    // Closing it keeps the request.
    await user.click(within(dialog).getByRole('button', { name: 'Keep the request' }));
    expect(mutations(state)).toEqual([]);
    await user.click(within(strip).getByRole('button', { name: 'Cancel…' }));
    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Withdraw request' }));
    expect(await screen.findByText('Reboot request withdrawn')).toBeInTheDocument();
    expect(mutations(state)).toEqual([{ method: 'DELETE', path: `${ROBOT_API}/actions/${ID}`, body: undefined }]);
    await waitFor(() => expect(screen.queryByTestId('last-operation')).not.toBeInTheDocument());
  });

  it('offers no Cancel for a running operation of one step', async () => {
    const op: Operation = { ...pending('reboot'), state: 'Running', startedAt: '2026-12-12T10:00:00Z' };
    await openRobot({ state: stateWith(op, pending('reboot')) });
    const strip = screen.getByTestId('last-operation');
    expect(strip).toHaveAttribute('data-state', 'Running');
    expect(within(strip).queryByTestId('operation-step')).not.toBeInTheDocument();
    expect(within(strip).queryByRole('button', { name: 'Cancel…' })).not.toBeInTheDocument();
  });

  it('offers Cancel to those who may ask for the action', async () => {
    // A viewer may not.
    const first = await openRobot({ state: stateWith(steps(), pending('refresh')), token: VIEWER_TOKEN });
    expect(screen.queryByRole('button', { name: 'Cancel…' })).not.toBeInTheDocument();
    first.unmount();

    // hosts.operate alone: a reboot may be withdrawn, a set-rdns request not (it needs hosts.update too).
    const operateOnly = sessionWith({ default: ['inventory.read', 'hosts.operate'] });
    const second = await openRobot({ state: stateWith(null, pending('reboot')), overrides: [operateOnly] });
    await waitFor(() => expect(screen.getByRole('button', { name: 'Cancel…' })).toBeInTheDocument());
    second.unmount();
    await openRobot({ state: stateWith(null, pending('set-rdns')), overrides: [operateOnly] });
    expect(screen.getByTestId('last-operation')).toHaveAttribute('data-state', 'Pending');
    expect(screen.queryByRole('button', { name: 'Cancel…' })).not.toBeInTheDocument();
  });

  it('shows a refused cancel in its dialog', async () => {
    const state = stateWith(steps(), pending('refresh'));
    const { user } = await openRobot({
      state,
      overrides: [
        http.delete('*/api/v1/hosts/:ns/:name/actions/:id', () =>
          HttpResponse.json(
            { error: { code: 'conflict', message: `meshihost default/robot-main-2345678: refresh (id ${ID}) is cleaning up; its cleanup cannot be cancelled` } },
            { status: 409 },
          ),
        ),
      ],
    });
    await user.click(screen.getByRole('button', { name: 'Cancel…' }));
    const dialog = screen.getByRole('dialog', { name: 'Cancel Refresh?' });
    await user.click(within(dialog).getByRole('button', { name: 'Cancel operation' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('Could not cancel Refresh: meshihost default/robot-main-2345678: refresh (id 5555555555555555) is cleaning up; its cleanup cannot be cancelled');
  });

  it('keeps the host while an operation of several steps runs', async () => {
    const state = stateWith(steps(), pending('refresh'));
    await openRobot({ state });
    const del = screen.getByRole('button', { name: 'Delete from inventory' });
    expect(del).toBeDisabled();
    expect(del).toHaveAttribute('title', 'Refresh is under way in steps: cancel it and wait for its cleanup, or wait for it to end');
    expect(screen.getByText('Refresh is under way in steps: cancel it and wait for its cleanup, or wait for it to end.')).toBeInTheDocument();
  });

  it('says to wait while the host cleans up, as its cleanup cannot be cancelled', async () => {
    const state = stateWith(steps({ step: 'disarm', stepIndex: 1, stepCount: 1, cleanup: true }), null);
    await openRobot({ state });
    const del = screen.getByRole('button', { name: 'Delete from inventory' });
    expect(del).toBeDisabled();
    expect(del).toHaveAttribute('title', 'Refresh is cleaning up; wait for its cleanup to end');
  });

  it('keeps the dialog with the operation chosen when the host shows another', async () => {
    const state = stateWith(null, pending('reboot'));
    const { user, queryClient } = await openRobot({ state });
    await user.click(within(screen.getByTestId('last-operation')).getByRole('button', { name: 'Cancel…' }));
    const dialog = screen.getByRole('dialog', { name: 'Withdraw the Reboot request?' });
    // The reboot ends, and another user asks for a power-off.
    const other = '7777777777777777';
    state.operationRequests['default/robot-main-2345678'] = { ...pending('power-off'), id: other, requestedBy: 'user:bob' };
    await queryClient.invalidateQueries();
    expect(await within(dialog).findByTestId('cancel-changed')).toHaveTextContent("This Reboot is no longer the host's operation");
    expect(screen.getByRole('dialog', { name: 'Withdraw the Reboot request?' })).toBe(dialog);
    await user.click(within(dialog).getByRole('button', { name: 'Withdraw request' }));
    // The request names the reboot, never the other user's power-off, which stays.
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(`has no operation request ${ID}`);
    expect(mutations(state)).toEqual([{ method: 'DELETE', path: `${ROBOT_API}/actions/${ID}`, body: undefined }]);
    expect(state.operationRequests['default/robot-main-2345678']?.id).toBe(other);
  });

  it('says when the operation chosen started meanwhile', async () => {
    const state = stateWith(null, { ...pending('refresh'), ...steps({ state: 'Pending', startedAt: null, step: '', stepIndex: 0, stepCount: 0, progress: '' }) });
    const { user, queryClient } = await openRobot({ state });
    await user.click(within(screen.getByTestId('last-operation')).getByRole('button', { name: 'Cancel…' }));
    const dialog = screen.getByRole('dialog', { name: 'Withdraw the Refresh request?' });
    expect(within(dialog).queryByTestId('cancel-changed')).not.toBeInTheDocument();
    // The host controller takes it up: its first step runs.
    (state.hosts.find((x) => x.name === 'robot-main-2345678') as HostDetail).lastOperation = steps({ step: 'arm', stepIndex: 1 });
    await queryClient.invalidateQueries();
    expect(await within(dialog).findByTestId('cancel-changed')).toHaveTextContent(
      'Refresh has started meanwhile: cancelling it now stops it after its current step and runs its cleanup.',
    );
    // The API answers with the operation as it runs: the toast says so, not that the request was withdrawn.
    await user.click(within(dialog).getByRole('button', { name: 'Withdraw request' }));
    expect(await screen.findByText('Refresh cancelled')).toBeInTheDocument();
    expect(screen.getByText('It stops after its current step and cleans up.')).toBeInTheDocument();
    expect(screen.queryByText('Refresh request withdrawn')).not.toBeInTheDocument();
    expect(mutations(state)).toEqual([{ method: 'DELETE', path: `${ROBOT_API}/actions/${ID}`, body: undefined }]);
  });

  it('refuses new requests while the host cleans up', async () => {
    const state = stateWith(steps({ step: 'disarm', stepIndex: 1, stepCount: 1, cleanup: true }), null);
    // A request written meanwhile with kubectl waits: the host shows the cleanup.
    state.operationRequests['default/robot-main-2345678'] = { ...pending('power-off'), id: '7777777777777777' };
    await openRobot({ state });
    const strip = screen.getByTestId('last-operation');
    expect(within(strip).getByTestId('operation-step')).toHaveTextContent('cleaning up, 1 of 1: disarm');
    const actions = screen.getByRole('group', { name: 'Host actions' });
    expect(within(actions).getByRole('button', { name: 'Refresh' })).toBeDisabled();
  });
});
