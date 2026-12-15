// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { createMockState, mutations, oneNamespaceState, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { renderApp } from '../../test/render';

const LEGACY = 'robot-main-2345601';

async function openArchive(opts: Parameters<typeof renderApp>[0] = {}) {
  const r = renderApp({ path: '/archive', ...opts });
  await screen.findByRole('heading', { level: 1, name: 'Archive' });
  return r;
}

async function rows(n: number) {
  await waitFor(() => expect(screen.queryAllByTestId('archive-row')).toHaveLength(n));
  return screen.queryAllByTestId('archive-row');
}

/** Archives the lab's Missing host as well: its server is gone from the listing. */
function archiveOldBox(state: MockState) {
  const h = state.hosts.find((x) => x.name === 'robot-lab-777001');
  if (!h) throw new Error('no robot-lab-777001 in the fixtures');
  h.archive = { reason: '', archivedBy: 'user:alice', archivedAt: '2026-12-02T10:00:00Z', price: null, since: '2023-06-15', sinceSource: 'firstSeen' };
  h.phase = 'Archived';
}

describe('archive page', () => {
  it('lists the archived hosts with when they came, their listing, price, who archived them and why', async () => {
    await openArchive({ state: oneNamespaceState() });
    const [row] = await rows(1);
    if (!row) throw new Error('no row');
    expect(within(row).getByRole('link', { name: 'legacy-01' })).toHaveAttribute('href', `/hosts/default/${LEGACY}`);
    expect(within(row).getByText(LEGACY)).toBeInTheDocument();
    expect(within(row).getByRole('link', { name: 'robot-main' })).toHaveAttribute('href', '/?account=robot-main');
    expect(within(row).getByTestId('provider-label')).toHaveTextContent('Hetzner Robot');
    expect(within(row).getByText('Mar 1, 2024')).toBeInTheDocument();
    expect(within(row).getByTestId('archive-removed')).toHaveTextContent('still listed (cancelled)');
    expect(within(row).getByText('€49.00/mo')).toBeInTheDocument();
    expect(within(row).getByText('Dec 10, 2026')).toBeInTheDocument();
    expect(within(row).getByText('by token:admin')).toBeInTheDocument();
    expect(within(row).getByTestId('archive-reason')).toHaveTextContent('Cancelled at the ISP; the term ends this month');
    expect(screen.getByTestId('archive-count')).toHaveTextContent('1 archived');
    // One namespace: no namespace column.
    expect(screen.queryByRole('columnheader', { name: 'Namespace' })).not.toBeInTheDocument();
  });

  it('says when the listing lost a server, and names the namespace with several', async () => {
    const state = createMockState();
    archiveOldBox(state);
    await openArchive({ state });
    await rows(2);
    expect(screen.getByRole('columnheader', { name: 'Namespace' })).toBeInTheDocument();
    const box = screen.getByRole('link', { name: 'old-box' }).closest('tr') as HTMLElement;
    expect(within(box).getByTestId('archive-removed')).toHaveTextContent('Dec 1, 2026');
    expect(within(box).getByTestId('archive-reason')).toHaveTextContent('—');
    expect(within(box).getByText('lab')).toBeInTheDocument();
  });

  it('marks the account of a host whose account was deleted', async () => {
    const state = oneNamespaceState();
    state.accounts = state.accounts.filter((a) => a.name !== 'robot-main');
    await openArchive({ state });
    const [row] = await rows(1);
    if (!row) throw new Error('no row');
    await waitFor(() => expect(within(row).getByTestId('account-deleted')).toHaveTextContent('robot-main'));
    expect(within(row).queryByRole('link', { name: 'robot-main' })).not.toBeInTheDocument();
    // Nothing lists it any more, and nothing would sync it if it were restored.
    expect(within(row).getByTestId('archive-removed')).toHaveTextContent('account deleted; last listed Dec 12, 2026');
    const restore = within(row).getByRole('button', { name: /^Restore legacy-01/ });
    expect(restore).toBeDisabled();
    expect(restore).toHaveAttribute('title', 'Its account was deleted: add the account again to restore the host');
  });

  it('restores a host, which leaves the archive', async () => {
    const state = oneNamespaceState();
    const { user } = await openArchive({ state });
    await rows(1);
    await user.click(screen.getByRole('button', { name: 'Restore legacy-01 (robot-main-2345601)' }));
    await screen.findByText('Host restored');
    await rows(0);
    expect(screen.getByText('Nothing archived')).toBeInTheDocument();
    // No Restore button is left: the focus goes to the heading.
    await waitFor(() => expect(screen.getByRole('heading', { level: 1, name: 'Archive' })).toHaveFocus());
    expect(mutations(state)).toEqual([{ method: 'DELETE', path: `/api/v1/hosts/default/${LEGACY}/archive`, body: undefined }]);
    expect(state.hosts.find((h) => h.name === LEGACY)?.phase).toBe('Available');
  });

  it('moves the focus to the next Restore button after a restore', async () => {
    const state = createMockState();
    archiveOldBox(state);
    const { user } = await openArchive({ state });
    await rows(2);
    // The API's order: by namespace, so the lab's old-box comes after legacy-01.
    await user.click(screen.getByRole('button', { name: 'Restore legacy-01 (robot-main-2345601)' }));
    await screen.findByText('Host restored');
    await rows(1);
    await waitFor(() => expect(screen.getByRole('button', { name: 'Restore old-box (robot-lab-777001)' })).toHaveFocus());
  });

  it('shows a viewer the archive without Restore', async () => {
    await openArchive({ token: VIEWER_TOKEN });
    await rows(1);
    expect(screen.queryByRole('button', { name: /Restore/ })).not.toBeInTheDocument();
  });

  it('is reached from the navigation', async () => {
    const { user, router } = renderApp();
    await user.click(await screen.findByRole('link', { name: 'Archive' }));
    await screen.findByRole('heading', { level: 1, name: 'Archive' });
    expect(router.state.location.pathname).toBe('/archive');
  });
});
