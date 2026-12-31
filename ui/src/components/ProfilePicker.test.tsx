// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { useState } from 'react';
import { describe, expect, it, vi } from 'vitest';
import { ApiClient } from '../api/client';
import type { ProfileRef } from '../api/types';
import { AuthContext, type AuthValue } from '../auth/auth-context';
import { ADMIN_TOKEN, createMockState, handlers, type MockState } from '../test/mockApi';
import { server } from '../test/server';
import { ProfilePicker } from './ProfilePicker';

/** Renders the picker alone: no page has it yet. */
async function renderPicker({
  arch = 'amd64',
  namespace = 'default',
  state = createMockState(),
  value = null as ProfileRef | null,
  keeps = false,
}: { arch?: string; namespace?: string; state?: MockState; value?: ProfileRef | null; keeps?: boolean } = {}) {
  server.use(...handlers(state));
  const onChange = vi.fn<(v: ProfileRef) => void>();
  function Host() {
    const [v, setV] = useState(value);
    return (
      <ProfilePicker
        namespace={namespace}
        arch={arch}
        value={v}
        keeps={keeps}
        onChange={(next) => {
          onChange(next);
          setV(next);
        }}
      />
    );
  }
  const client = new ApiClient({ token: ADMIN_TOKEN, baseUrl: 'http://localhost/api/v1' });
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <AuthContext value={{ client } as AuthValue}>
        <Host />
      </AuthContext>
    </QueryClientProvider>,
  );
  await screen.findByRole('radio', { name: 'ubuntu-26.04' });
  return { onChange, user: userEvent.setup() };
}

const radio = (name: string) => screen.getByRole('radio', { name, hidden: true });

describe('ProfilePicker', () => {
  it('offers the published profiles and those of the namespace, and answers the source and the name', async () => {
    const { onChange, user } = await renderPicker();
    await screen.findByRole('radio', { name: 'web' });
    const names = (group: string) =>
      within(screen.getByRole('group', { name: group }))
        .getAllByRole('radio', { hidden: true })
        .map((r) => document.getElementById(r.getAttribute('aria-labelledby') ?? '')?.textContent);
    expect(names('Published')).toEqual(['ubuntu-26.04', 'ubuntu-24.04', 'debian-13', 'archlinux', 'talos-1.15', 'freebsd-15.1', 'cachyos', 'talos-1.14']);
    expect(names('Yours')).toEqual(['arch', 'db', 'fresh', 'web']);

    await user.click(radio('debian-13'));
    expect(onChange).toHaveBeenLastCalledWith({ profileSource: 'published', profile: 'debian-13' });
    await user.click(radio('web'));
    expect(onChange).toHaveBeenLastCalledWith({ profileSource: 'own', profile: 'web' });
    expect(radio('web')).toBeChecked();
    expect(radio('debian-13')).not.toBeChecked();
  });

  it('keeps the published profiles meshi does not offer closed, and lets one pick them', async () => {
    const { onChange, user } = await renderPicker();
    const others = radio('freebsd-15.1').closest('details');
    expect(others).not.toHaveAttribute('open');
    expect(others).toHaveTextContent("They are ump's; meshi does not offer them itself.");
    expect(radio('ubuntu-26.04').closest('details')).toBeNull();
    await user.click(screen.getByText('Other published profiles'));
    await user.click(radio('cachyos'));
    expect(onChange).toHaveBeenLastCalledWith({ profileSource: 'published', profile: 'cachyos' });
    expect(others).toHaveAttribute('open');
  });

  it('disables a profile meshi cannot install, with the reason the API gives', async () => {
    const state = createMockState();
    const web = state.profiles.own.find((p) => p.name === 'web');
    if (web) Object.assign(web, { installable: false, reason: 'its layout keeps data, which this meshi cannot install yet' });
    await renderPicker({ state });
    await screen.findByRole('radio', { name: 'web' });
    expect(radio('freebsd-15.1')).toBeDisabled();
    expect(radio('freebsd-15.1')).toHaveAccessibleDescription(expect.stringContaining('FreeBSD (freebsd-15.1) installs in two steps'));
    expect(radio('web')).toBeDisabled();
    expect(radio('web')).toHaveAccessibleDescription(expect.stringContaining('its layout keeps data'));
    expect(radio('debian-13')).toBeEnabled();
  });

  it('disables, where the data is kept, the systems that cannot take an old one\'s place, with the reason', async () => {
    const { user, onChange } = await renderPicker({ keeps: true });
    await screen.findByRole('radio', { name: 'web' });
    for (const [name, system] of [
      ['archlinux', 'Arch Linux'],
      ['arch', 'Arch Linux'],
      ['cachyos', 'CachyOS'],
    ] as const) {
      expect(radio(name)).toBeDisabled();
      expect(radio(name)).toHaveAccessibleDescription(expect.stringContaining(`${system} cannot be put into existing partitions yet: choose disk by disk`));
    }
    // why it cannot be installed at all goes first
    expect(radio('freebsd-15.1')).toHaveAccessibleDescription(expect.stringContaining('FreeBSD (freebsd-15.1) installs in two steps'));
    await user.click(radio('debian-13'));
    expect(onChange).toHaveBeenLastCalledWith({ profileSource: 'published', profile: 'debian-13' });
  });

  it('disables what is not valid, not checked or unknown to ump, with the reason', async () => {
    await renderPicker();
    await screen.findByRole('radio', { name: 'web' });
    for (const [name, reason] of [
      ['db', 'not valid: profile db: user dba: no such user in users.yaml'],
      ['fresh', 'meshi is checking it'],
      ['talos-1.14', "this meshi's ump does not know the family talos"],
    ] as const) {
      expect(radio(name)).toBeDisabled();
      expect(radio(name)).toHaveAccessibleDescription(expect.stringContaining(reason));
    }
    expect(radio('web')).toBeEnabled();
  });

  it("disables a profile the host's architecture is not of", async () => {
    await renderPicker({ arch: 'arm64' });
    await screen.findByRole('radio', { name: 'web' });
    expect(radio('archlinux')).toBeDisabled();
    expect(radio('archlinux')).toHaveAccessibleDescription(expect.stringContaining('for amd64 only; the host is arm64'));
    expect(radio('arch')).toBeDisabled();
    expect(radio('debian-13')).toBeEnabled();
    // The storage does not say which architectures it has CachyOS for.
    expect(radio('cachyos')).toBeEnabled();
    expect(radio('cachyos')).toHaveAccessibleDescription(expect.stringContaining('the architectures of the profile are not known'));
  });

  it('allows every architecture on a host that does not say its own', async () => {
    await renderPicker({ arch: '' });
    await screen.findByRole('radio', { name: 'web' });
    expect(radio('archlinux')).toBeEnabled();
    expect(radio('archlinux')).toHaveAccessibleDescription(expect.stringContaining('for amd64; the architecture of the host is not known'));
    expect(radio('db')).toBeDisabled();
  });

  it('shows the profiles of the host\'s namespace only, and one that waits for the storage as not checked', async () => {
    await renderPicker({ namespace: 'lab' });
    expect(await screen.findByRole('radio', { name: 'edge' })).toBeDisabled();
    expect(radio('edge')).toHaveAccessibleDescription(expect.stringContaining("not checked: ump's storage cannot be read"));
    expect(screen.queryByRole('radio', { name: 'web' })).not.toBeInTheDocument();
  });

  it('shows the picked profile also among the others', async () => {
    await renderPicker({ value: { profileSource: 'published', profile: 'cachyos' } });
    expect(radio('cachyos')).toBeChecked();
    expect(radio('cachyos').closest('details')).toHaveAttribute('open');
  });
});
