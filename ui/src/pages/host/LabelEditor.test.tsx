// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';
import { createMockState, mutations } from '../../test/mockApi';
import { renderApp } from '../../test/render';
import { LabelEditor } from './LabelEditor';

const labels = {
  'meshi.zhurko.de/account': 'robot-main',
  'meshi.zhurko.de/provider': 'hetzner-robot',
  role: 'worker',
  env: 'prod',
};

function setup(onSave = vi.fn((patch: Record<string, string | null>) => Promise.resolve({ labels: applyPatch(labels, patch) }))) {
  const user = userEvent.setup();
  render(<LabelEditor labels={labels} readOnly={false} saving={false} onSave={onSave} />);
  return { user, onSave };
}

function applyPatch(l: Record<string, string>, patch: Record<string, string | null>) {
  const out = { ...l };
  for (const [k, v] of Object.entries(patch)) {
    if (v === null) delete out[k];
    else out[k] = v;
  }
  return out;
}

describe('label editor', () => {
  it("shows meshi's labels read-only and the operators' editable", () => {
    setup();
    const system = screen.getByRole('list', { name: 'System labels' });
    expect(within(system).getByText('account')).toBeInTheDocument();
    expect(within(system).getByText('robot-main')).toBeInTheDocument();
    expect(within(system).queryByRole('textbox')).not.toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Value of label role' })).toHaveValue('worker');
    expect(screen.queryByRole('textbox', { name: /Value of label meshi/ })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Save labels' })).not.toBeInTheDocument();
  });

  it('sends a merge patch: changed and new values, null for removed keys', async () => {
    const { user, onSave } = setup();
    const role = screen.getByRole('textbox', { name: 'Value of label role' });
    await user.clear(role);
    await user.type(role, 'control-plane');
    await user.click(screen.getByRole('button', { name: 'Remove label env' }));
    await user.type(screen.getByRole('textbox', { name: 'New label key' }), 'example.com/zone');
    await user.type(screen.getByRole('textbox', { name: 'New label value' }), 'a');
    await user.click(screen.getByRole('button', { name: 'Add label' }));
    expect(screen.getByText('3 changes')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Save labels' }));
    expect(onSave).toHaveBeenCalledOnce();
    expect(onSave).toHaveBeenCalledWith({ role: 'control-plane', env: null, 'example.com/zone': 'a' });
  });

  it('undoes a removal and discards changes', async () => {
    const { user } = setup();
    await user.click(screen.getByRole('button', { name: 'Remove label env' }));
    expect(screen.getByText('1 change')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Keep label env' }));
    expect(screen.queryByText('1 change')).not.toBeInTheDocument();
    await user.clear(screen.getByRole('textbox', { name: 'Value of label role' }));
    await user.click(screen.getByRole('button', { name: 'Discard' }));
    expect(screen.getByRole('textbox', { name: 'Value of label role' })).toHaveValue('worker');
  });

  it("refuses meshi's own keys, bad keys and keys that are set already", async () => {
    const { user } = setup();
    const key = screen.getByRole('textbox', { name: 'New label key' });
    await user.type(key, 'meshi.zhurko.de/account');
    await user.click(screen.getByRole('button', { name: 'Add label' }));
    expect(screen.getByRole('alert')).toHaveTextContent("meshi's own");
    await user.clear(key);
    await user.type(key, 'bad key');
    await user.click(screen.getByRole('button', { name: 'Add label' }));
    expect(screen.getByRole('alert')).toHaveTextContent('letters, digits');
    await user.clear(key);
    await user.type(key, 'role');
    await user.click(screen.getByRole('button', { name: 'Add label' }));
    expect(screen.getByRole('alert')).toHaveTextContent('role is set already');
  });

  it('shows the API refusal', async () => {
    const onSave = vi.fn(() => Promise.reject(new Error('labels: value of "role": must be 63 characters or less')));
    const { user } = setup(onSave);
    await user.type(screen.getByRole('textbox', { name: 'Value of label role' }), '-x');
    await user.click(screen.getByRole('button', { name: 'Save labels' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('must be 63 characters or less');
  });

  it('follows label changes made elsewhere and leaves them out of the patch', async () => {
    const user = userEvent.setup();
    const onSave = vi.fn((patch: Record<string, string | null>) => Promise.resolve({ labels: applyPatch(labels, patch) }));
    const props = { readOnly: false, saving: false, onSave };
    const { rerender } = render(<LabelEditor labels={labels} {...props} />);
    // Another operator adds team=infra and changes env.
    rerender(<LabelEditor labels={{ ...labels, team: 'infra', env: 'staging' }} {...props} />);
    expect(screen.getByRole('textbox', { name: 'Value of label team' })).toHaveValue('infra');
    expect(screen.getByRole('textbox', { name: 'Value of label env' })).toHaveValue('staging');
    expect(screen.queryByRole('button', { name: 'Save labels' })).not.toBeInTheDocument();
    await user.type(screen.getByRole('textbox', { name: 'New label key' }), 'zone');
    await user.type(screen.getByRole('textbox', { name: 'New label value' }), 'a{Enter}');
    expect(screen.getByText('1 change')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Save labels' }));
    expect(onSave).toHaveBeenCalledWith({ zone: 'a' });
  });

  it('keeps the edits in progress when the labels change elsewhere', async () => {
    const user = userEvent.setup();
    const onSave = vi.fn((patch: Record<string, string | null>) => Promise.resolve({ labels: applyPatch(labels, patch) }));
    const props = { readOnly: false, saving: false, onSave };
    const { rerender } = render(<LabelEditor labels={labels} {...props} />);
    const role = screen.getByRole('textbox', { name: 'Value of label role' });
    await user.clear(role);
    await user.type(role, 'control-plane');
    // Meanwhile env goes and team comes.
    const { env: _env, ...rest } = labels;
    rerender(<LabelEditor labels={{ ...rest, team: 'infra' }} {...props} />);
    expect(screen.getByRole('textbox', { name: 'Value of label role' })).toHaveValue('control-plane');
    expect(screen.getByRole('textbox', { name: 'Value of label team' })).toHaveValue('infra');
    expect(screen.queryByRole('textbox', { name: 'Value of label env' })).not.toBeInTheDocument();
    expect(screen.getByText('1 change')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Save labels' }));
    expect(onSave).toHaveBeenCalledWith({ role: 'control-plane' });
  });

  it('patches the host through the API on the host page', async () => {
    const state = createMockState();
    const { user } = renderApp({ path: '/hosts/default/robot-main-2345678', state });
    await screen.findByRole('heading', { level: 1, name: 'robot-main-2345678' });
    await user.type(screen.getByRole('textbox', { name: 'New label key' }), 'team');
    await user.type(screen.getByRole('textbox', { name: 'New label value' }), 'infra{Enter}');
    await user.click(screen.getByRole('button', { name: 'Save labels' }));
    await waitFor(() =>
      expect(mutations(state)).toEqual([
        { method: 'PATCH', path: '/api/v1/hosts/default/robot-main-2345678', body: { labels: { team: 'infra' } } },
      ]),
    );
    await waitFor(() => expect(screen.getByRole('textbox', { name: 'Value of label team' })).toHaveValue('infra'));
    expect(screen.queryByRole('button', { name: 'Save labels' })).not.toBeInTheDocument();
    expect(state.hosts.find((h) => h.name === 'robot-main-2345678')?.labels).toMatchObject({ team: 'infra', role: 'worker' });
  });
});
