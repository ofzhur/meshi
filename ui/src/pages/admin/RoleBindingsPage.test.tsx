// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { createMockState, mutations, oneNamespaceState } from '../../test/mockApi';
import type { RoleGrant } from '../../api/types';
import { accessReadOnly, createMockAdmin, renderAdmin, type RenderAdminOptions } from '../../test/mockAdminApi';

async function openBindings(opts: RenderAdminOptions = {}) {
  const r = renderAdmin({ path: '/admin/role-bindings', ...opts });
  await screen.findByRole('heading', { level: 2, name: 'Role bindings' });
  await waitFor(() => expect(screen.getAllByTestId('binding-row').length).toBeGreaterThan(0));
  return r;
}

const row = (name: string) => screen.getByRole('row', { name: `Binding ${name}` });

describe('role bindings page', () => {
  it('lists the bindings with their role, namespaces, subjects, source, expiry and warnings', async () => {
    await openBindings();
    const rows = screen.getAllByTestId('binding-row');
    expect(rows).toHaveLength(8);
    expect(rows[0]).toHaveAccessibleName('Binding platform-admins');

    const platform = row('platform-admins');
    expect(within(platform).getByText('configuration')).toBeInTheDocument();
    expect(within(platform).getByText('read-only')).toBeInTheDocument();
    expect(within(platform).queryByRole('button', { name: 'Edit platform-admins' })).not.toBeInTheDocument();
    expect(within(platform).queryByRole('button', { name: 'Delete platform-admins' })).not.toBeInTheDocument();
    expect(within(within(platform).getByRole('list', { name: 'Subjects' })).getByText(/platform-admins/)).toBeInTheDocument();

    const lab = row('lab-operators');
    expect(within(lab).getByText('kubectl')).toBeInTheDocument();
    expect(within(lab).getByText('operator')).toBeInTheDocument();
    expect(within(lab).getByText('lab')).toBeInTheDocument();

    expect(within(row('contractors')).getByText('expired')).toBeInTheDocument();
    expect(within(within(row('ghost-admin')).getByRole('list', { name: 'Warnings' })).getByText('no user ghost')).toBeInTheDocument();
  });

  it('lists both bindings of the first administrator, which share the name bootstrap', async () => {
    const admin = createMockAdmin();
    const bootstrap = admin.bindings[0]!;
    admin.bindings = [
      { ...bootstrap, name: 'bootstrap', role: 'user-admin', subjects: [{ kind: 'User', name: 'admin' }], description: '' },
      { ...bootstrap, name: 'bootstrap', role: 'admin', subjects: [{ kind: 'User', name: 'admin' }], description: '' },
      ...admin.bindings.slice(1),
    ];
    const errors = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    try {
      await openBindings({ admin });
      const rows = screen.getAllByRole('row', { name: 'Binding bootstrap' });
      expect(rows.map((r) => within(r).getAllByText(/^(user-admin|admin)$/)[0]?.textContent)).toEqual(['user-admin', 'admin']);
      expect(errors.mock.calls.flat().join('\n')).not.toMatch(/same key/);
    } finally {
      errors.mockRestore();
    }
  });

  it('shows the YAML of a binding with a copy button', async () => {
    const { user } = await openBindings();
    await user.click(within(row('lab-operators')).getByRole('button', { name: 'View YAML of lab-operators' }));
    const dialog = await screen.findByRole('dialog', { name: 'YAML of lab-operators' });
    const yaml = await within(dialog).findByTestId('binding-yaml');
    expect(yaml).toHaveTextContent('kind: MeshiRoleBinding');
    expect(yaml).toHaveTextContent('role: operator');
    expect(yaml).toHaveTextContent('name: otto');
    expect(within(dialog).getByRole('button', { name: /^Copy/ })).toBeInTheDocument();
  });

  it('creates a binding', async () => {
    const state = createMockState();
    const { user } = await openBindings({ state });
    await user.click(screen.getByRole('button', { name: 'New binding' }));
    const dialog = await screen.findByRole('dialog', { name: 'New role binding' });
    await user.selectOptions(within(dialog).getByLabelText(/^Role/), 'operator');
    await user.click(within(dialog).getByRole('radio', { name: 'These namespaces' }));
    await user.type(within(dialog).getByRole('textbox', { name: 'Namespace names' }), 'lab');
    await user.type(within(dialog).getByRole('combobox', { name: 'Subject 1 name' }), 'bob');
    expect(within(dialog).getByLabelText(/^Name\*?$/)).toHaveValue('bob-operator');
    await user.type(within(dialog).getByLabelText(/^Description/), 'On call in lab');
    await user.click(within(dialog).getByRole('button', { name: 'Create binding' }));

    expect(await screen.findByText('Binding created')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      {
        method: 'POST',
        path: '/api/v1/rolebindings',
        body: {
          name: 'bob-operator',
          role: 'operator',
          namespaces: ['lab'],
          subjects: [{ kind: 'User', name: 'bob' }],
          description: 'On call in lab',
          expiresAt: null,
        },
      },
    ]);
    expect(await screen.findByRole('row', { name: 'Binding bob-operator' })).toBeInTheDocument();
  });

  it('checks the form before it sends anything', async () => {
    const state = createMockState();
    const { user } = await openBindings({ state });
    await user.click(screen.getByRole('button', { name: 'New binding' }));
    const dialog = await screen.findByRole('dialog', { name: 'New role binding' });
    await user.click(within(dialog).getByRole('radio', { name: 'These namespaces' }));
    await user.selectOptions(within(dialog).getByRole('combobox', { name: 'Subject 1 kind' }), 'Group');
    await user.selectOptions(within(dialog).getByRole('combobox', { name: 'Subject 1 identity provider' }), 'google');
    await user.type(within(dialog).getByRole('textbox', { name: 'Subject 1 name' }), 'staff');
    await user.click(within(dialog).getByRole('button', { name: 'Create binding' }));
    expect(within(dialog).getByText('name at least one namespace, or choose all namespaces')).toBeInTheDocument();
    expect(within(dialog).getByText('Google sends no groups: bind an Email or a Subject')).toBeInTheDocument();
    expect(mutations(state)).toEqual([]);
  });

  it('warns before saving a role the caller lacks, and shows the refusal with its reason', async () => {
    const { user } = await openBindings({ signedInAs: 'uma' });
    await user.click(screen.getByRole('button', { name: 'New binding' }));
    const dialog = await screen.findByRole('dialog', { name: 'New role binding' });
    await user.type(within(dialog).getByRole('combobox', { name: 'Subject 1 name' }), 'bob');
    expect(within(dialog).getByTestId('binding-warning')).toHaveTextContent(/inventory\.read/);
    await user.click(within(dialog).getByRole('button', { name: 'Create binding' }));
    const alert = await within(dialog).findByRole('alert');
    expect(alert).toHaveTextContent('Refused: this would give access you do not hold yourself.');
    expect(alert).toHaveTextContent('this would give inventory.read in all namespaces, which you do not hold there');
    expect(screen.getByRole('dialog', { name: 'New role binding' })).toBeInTheDocument();
  });

  it('shows the refusal of a binding that names no user', async () => {
    const state = createMockState();
    const { user } = await openBindings({ state });
    await user.click(screen.getByRole('button', { name: 'New binding' }));
    const dialog = await screen.findByRole('dialog', { name: 'New role binding' });
    await user.type(within(dialog).getByRole('combobox', { name: 'Subject 1 name' }), 'nobody');
    await user.click(within(dialog).getByRole('button', { name: 'Create binding' }));
    const alert = await within(dialog).findByRole('alert');
    expect(alert).toHaveTextContent('Refused: there is no such user.');
    expect(alert).toHaveTextContent('no user nobody: a binding through the API names users that exist; make the user first');
    expect(screen.queryByRole('row', { name: /^Binding nobody/ })).not.toBeInTheDocument();
  });

  it('refuses a binding that names the caller', async () => {
    const { user } = await openBindings();
    await user.click(screen.getByRole('button', { name: 'New binding' }));
    const dialog = await screen.findByRole('dialog', { name: 'New role binding' });
    await user.type(within(dialog).getByRole('combobox', { name: 'Subject 1 name' }), 'alice');
    expect(within(dialog).getByTestId('binding-warning')).toHaveTextContent(/names you/);
    await user.click(within(dialog).getByRole('button', { name: 'Create binding' }));
    const alert = await within(dialog).findByRole('alert');
    expect(alert).toHaveTextContent('Refused: you cannot change a binding that names you.');
    expect(alert).toHaveTextContent('binding alice-viewer names you; another user-admin must change it');
  });

  it('does not offer to change bindings that name the caller', async () => {
    await openBindings();
    expect(within(row('alice-admin')).getByRole('button', { name: 'Edit alice-admin' })).toBeDisabled();
    expect(within(row('alice-admin')).getByRole('button', { name: 'Delete alice-admin' })).toBeDisabled();
    expect(within(row('viewers')).getByRole('button', { name: 'Edit viewers' })).toBeEnabled();
  });

  it('edits a binding with the version it read', async () => {
    const state = createMockState();
    const { user } = await openBindings({ state });
    await user.click(within(row('viewers')).getByRole('button', { name: 'Edit viewers' }));
    const dialog = await screen.findByRole('dialog', { name: 'Edit binding viewers' });
    expect(within(dialog).queryByLabelText(/^Name\*?$/)).not.toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Remove subject 3' }));
    await user.click(within(dialog).getByRole('button', { name: 'Save binding' }));
    expect(await screen.findByText('Binding saved')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      {
        method: 'PUT',
        path: '/api/v1/rolebindings/viewers',
        body: {
          role: 'viewer',
          namespaces: ['*'],
          subjects: [
            { kind: 'User', name: 'bob' },
            { kind: 'User', name: 'nina' },
          ],
          description: '',
          expiresAt: null,
          resourceVersion: '1',
        },
      },
    ]);
  });

  it('deletes a binding after confirmation', async () => {
    const state = createMockState();
    const { user } = await openBindings({ state });
    await user.click(within(row('default-viewers')).getByRole('button', { name: 'Delete default-viewers' }));
    const dialog = await screen.findByRole('dialog', { name: 'Delete binding default-viewers?' });
    await user.click(within(dialog).getByRole('button', { name: 'Delete binding' }));
    await waitFor(() => expect(screen.queryByRole('row', { name: 'Binding default-viewers' })).not.toBeInTheDocument());
    expect(mutations(state)).toEqual([{ method: 'DELETE', path: '/api/v1/rolebindings/default-viewers', body: undefined }]);
  });

  it('shows why the last user-admin cannot lose access', async () => {
    const admin = createMockAdmin();
    admin.bindings = admin.bindings
      .filter((b) => b.name !== 'platform-admins')
      .map((b) => (b.name === 'access-admins' ? { ...b, subjects: [{ kind: 'User' as const, name: 'otto' }] } : b));
    const { user } = await openBindings({ signedInAs: 'uma', admin });
    await user.click(within(row('access-admins')).getByRole('button', { name: 'Delete access-admins' }));
    const dialog = await screen.findByRole('dialog', { name: 'Delete binding access-admins?' });
    await user.click(within(dialog).getByRole('button', { name: 'Delete binding' }));
    const alert = await within(dialog).findByRole('alert');
    expect(alert).toHaveTextContent('Refused: nobody would be left who can manage access.');
    expect(alert).toHaveTextContent('give another user user-admin first');
    expect(row('access-admins')).toBeInTheDocument();
  });

  it('shows no changes to people who may only read access', async () => {
    const state = createMockState();
    await openBindings({ state, overrides: [accessReadOnly(state)] });
    expect(screen.queryByRole('button', { name: 'New binding' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Edit / })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Delete / })).not.toBeInTheDocument();
    expect(within(row('viewers')).getByRole('button', { name: 'View YAML of viewers' })).toBeInTheDocument();
  });
});

describe('role bindings with one namespace in use', () => {
  /** The administration fake with its bindings for all namespaces only. */
  function allNamespacesOnly() {
    const admin = createMockAdmin();
    admin.bindings = admin.bindings.filter((b) => b.namespaces.includes('*'));
    return admin;
  }

  it('makes a binding for all namespaces without asking, and names no namespace', async () => {
    const state = oneNamespaceState();
    const { user } = await openBindings({ state, admin: allNamespacesOnly() });
    expect(screen.queryByRole('columnheader', { name: 'Namespaces' })).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'New binding' }));
    const dialog = await screen.findByRole('dialog', { name: 'New role binding' });
    expect(dialog).toHaveAccessibleDescription(/in every namespace, also those added later/);
    expect(within(dialog).queryByRole('radio', { name: 'All namespaces' })).not.toBeInTheDocument();
    expect(within(dialog).queryByRole('textbox', { name: 'Namespace names' })).not.toBeInTheDocument();
    await user.selectOptions(within(dialog).getByLabelText(/^Role/), 'operator');
    await user.type(within(dialog).getByRole('combobox', { name: 'Subject 1 name' }), 'bob');
    await user.click(within(dialog).getByRole('button', { name: 'Create binding' }));

    expect(await screen.findByText('Binding created')).toBeInTheDocument();
    expect(screen.getByText('bob-operator: operator')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      expect.objectContaining({
        method: 'POST',
        path: '/api/v1/rolebindings',
        body: expect.objectContaining({ name: 'bob-operator', role: 'operator', namespaces: ['*'] }) as unknown,
      }),
    ]);
  });

  it('keeps the namespaces of a binding that names some', async () => {
    const { user } = await openBindings({ state: oneNamespaceState() });
    expect(screen.getByRole('columnheader', { name: 'Namespaces' })).toBeInTheDocument();
    await user.click(within(row('lab-operators')).getByRole('button', { name: 'Edit lab-operators' }));
    const dialog = await screen.findByRole('dialog', { name: 'Edit binding lab-operators' });
    expect(within(dialog).getByRole('radio', { name: 'These namespaces' })).toBeChecked();
    expect(within(dialog).getByRole('textbox', { name: 'Namespace names' })).toHaveValue('lab');
  });

  /** One namespace in use, signed in as alice with these roles besides user-admin in all namespaces. */
  async function newBindingAs(...roles: RoleGrant[]) {
    const state = oneNamespaceState();
    const alice = state.auth.users.find((u) => u.name === 'alice')!;
    alice.roles = [{ role: 'user-admin', namespaces: ['*'] }, ...roles];
    const r = await openBindings({ state, admin: allNamespacesOnly() });
    await r.user.click(screen.getByRole('button', { name: 'New binding' }));
    const dialog = await screen.findByRole('dialog', { name: 'New role binding' });
    return { ...r, state, dialog };
  }

  it('names the namespaces where the caller holds a role it does not hold in all', async () => {
    const { user, state, dialog } = await newBindingAs({ role: 'viewer', namespaces: ['*'] }, { role: 'operator', namespaces: ['default'] });
    // viewer is held in all namespaces: nothing to choose.
    expect(within(dialog).queryByRole('radio', { name: 'These namespaces' })).not.toBeInTheDocument();
    await user.selectOptions(within(dialog).getByLabelText(/^Role/), 'operator');
    expect(within(dialog).getByRole('radio', { name: 'These namespaces' })).toBeChecked();
    expect(within(dialog).getByRole('textbox', { name: 'Namespace names' })).toHaveValue('default');
    expect(dialog).toHaveTextContent('You hold operator only in default, so a binding can give it only there.');
    expect(within(dialog).queryByTestId('binding-warning')).not.toBeInTheDocument();
    await user.type(within(dialog).getByRole('combobox', { name: 'Subject 1 name' }), 'bob');
    await user.click(within(dialog).getByRole('button', { name: 'Create binding' }));

    expect(await screen.findByText('Binding created')).toBeInTheDocument();
    expect(screen.getByText('bob-operator: operator in default')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      expect.objectContaining({
        method: 'POST',
        path: '/api/v1/rolebindings',
        body: expect.objectContaining({ role: 'operator', namespaces: ['default'] }) as unknown,
      }),
    ]);
  });

  it('gives a role held in all namespaces in all of them, also after naming some for another role', async () => {
    const { user, state, dialog } = await newBindingAs({ role: 'viewer', namespaces: ['*'] }, { role: 'operator', namespaces: ['default'] });
    await user.selectOptions(within(dialog).getByLabelText(/^Role/), 'operator');
    expect(within(dialog).getByRole('textbox', { name: 'Namespace names' })).toHaveValue('default');
    await user.selectOptions(within(dialog).getByLabelText(/^Role/), 'viewer');
    expect(within(dialog).queryByRole('radio', { name: 'These namespaces' })).not.toBeInTheDocument();
    await user.type(within(dialog).getByRole('combobox', { name: 'Subject 1 name' }), 'bob');
    await user.click(within(dialog).getByRole('button', { name: 'Create binding' }));

    expect(await screen.findByText('bob-viewer: viewer')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      expect.objectContaining({ method: 'POST', body: expect.objectContaining({ role: 'viewer', namespaces: ['*'] }) as unknown }),
    ]);
  });

  it('shows a user-admin without an inventory role that meshi refuses it in all namespaces', async () => {
    const { user, dialog } = await newBindingAs();
    expect(within(dialog).getByRole('radio', { name: 'All namespaces' })).toBeChecked();
    expect(within(dialog).getByTestId('binding-warning')).toHaveTextContent(
      'You do not hold inventory.read in all namespaces: meshi refuses to give it.',
    );
    expect(dialog).not.toHaveTextContent('You hold viewer only');
    await user.selectOptions(within(dialog).getByLabelText(/^Role/), 'user-admin');
    expect(within(dialog).queryByRole('radio', { name: 'All namespaces' })).not.toBeInTheDocument();
    expect(within(dialog).queryByTestId('binding-warning')).not.toBeInTheDocument();
  });

  it('says what deleting a binding for all namespaces takes, without the namespaces', async () => {
    const { user } = await openBindings({ state: oneNamespaceState(), admin: allNamespacesOnly() });
    await user.click(within(row('viewers')).getByRole('button', { name: 'Delete viewers' }));
    const dialog = await screen.findByRole('dialog', { name: 'Delete binding viewers?' });
    expect(dialog).toHaveTextContent('Its subjects lose viewer at their next request');
  });
});
