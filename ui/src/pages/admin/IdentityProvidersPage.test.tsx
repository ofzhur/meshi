// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { createMockState, mutations } from '../../test/mockApi';
import { accessReadOnly, CAROL_SUBJECT, renderAdmin } from '../../test/mockAdminApi';
import { sessionMethods } from '../../test/mockAuth';

const card = (name: string) => screen.getByRole('region', { name: `Identity provider ${name}` });

describe('identity providers page', () => {
  it('shows each provider with its state, callback URL, restrictions and client secret expiry', async () => {
    renderAdmin({ path: '/admin/identity-providers' });
    await screen.findByRole('heading', { level: 2, name: 'Identity providers' });
    await waitFor(() => expect(screen.getAllByTestId('provider-card')).toHaveLength(3));

    const google = card('Google');
    expect(within(google).getByTestId('provider-state')).toHaveTextContent('Ready');
    expect(within(google).getByText('http://localhost:3000/auth/callback/google')).toBeInTheDocument();
    expect(within(google).getByRole('button', { name: 'Copy the callback URL of Google' })).toBeInTheDocument();
    expect(within(google).getByText('domains: example.com')).toBeInTheDocument();
    expect(within(google).queryByTestId('secret-expiry')).not.toBeInTheDocument();

    const corp = card('Example Corp');
    expect(within(corp).getByTestId('provider-state')).toHaveTextContent('Not ready');
    expect(within(corp).getByText(/discovery failed/)).toBeInTheDocument();
    expect(within(corp).getByTestId('secret-expiry')).toHaveTextContent('expires in 12 days');

    expect(within(card('GitHub')).getByTestId('secret-expiry')).toHaveTextContent(/^expired on \d{4}-\d{2}-\d{2}$/);
    expect(within(google).getByRole('link', { name: 'Details and test sign-in of Google' })).toHaveAttribute(
      'href',
      '/admin/identity-providers/google',
    );
  });

  it('shows the last test sign-in and grants a role to its subject only on confirmation', async () => {
    const state = createMockState();
    const { user } = renderAdmin({ path: '/admin/identity-providers/google', state });
    const result = await screen.findByTestId('test-result');
    expect(result).toHaveTextContent('Every check passed, but no binding matches');
    expect(within(result).getByText(CAROL_SUBJECT)).toBeInTheDocument();
    expect(within(result).getAllByText('carol@example.com')).toHaveLength(2);
    expect(within(within(result).getByRole('region', { name: 'Checks' })).getAllByRole('listitem')).toHaveLength(3);
    expect(screen.getByRole('link', { name: /Test sign-in/ })).toHaveAttribute('href', '/auth/login/google?test=1');

    await user.click(within(result).getByRole('button', { name: /^Grant a role/ }));
    let dialog = await screen.findByRole('dialog', { name: 'Grant a role' });
    expect(within(dialog).getByRole('combobox', { name: 'Subject 1 kind' })).toHaveValue('Subject');
    expect(within(dialog).getByRole('combobox', { name: 'Subject 1 identity provider' })).toHaveValue('google');
    expect(within(dialog).getByRole('textbox', { name: 'Subject 1 name' })).toHaveValue(CAROL_SUBJECT);
    await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(mutations(state)).toEqual([]);

    await user.click(within(result).getByRole('button', { name: /^Grant a role/ }));
    dialog = await screen.findByRole('dialog', { name: 'Grant a role' });
    await user.selectOptions(within(dialog).getByLabelText(/^Role/), 'operator');
    expect(mutations(state)).toEqual([]);
    await user.click(within(dialog).getByRole('button', { name: 'Create binding' }));
    expect(await screen.findByText('Binding created')).toBeInTheDocument();
    expect(mutations(state)).toEqual([
      {
        method: 'POST',
        path: '/api/v1/rolebindings',
        body: expect.objectContaining({
          role: 'operator',
          namespaces: ['*'],
          subjects: [{ kind: 'Subject', provider: 'google', name: CAROL_SUBJECT }],
        }) as unknown,
      },
    ]);
  });

  it('shows a refused test with its checks, groups and warnings, and grants to a group', async () => {
    const state = createMockState();
    const { user } = renderAdmin({ path: '/admin/identity-providers/github', state });
    const result = await screen.findByTestId('test-result');
    expect(result).toHaveTextContent('The sign-in would be refused.');
    expect(result).toHaveTextContent('membership pending');
    expect(within(result).getByText('and 137 more')).toBeInTheDocument();
    expect(within(within(result).getByRole('list', { name: 'Warnings' })).getByText(/first 100 are shown/)).toBeInTheDocument();

    await user.click(within(result).getByRole('button', { name: 'Grant a role to the group example/platform' }));
    const dialog = await screen.findByRole('dialog', { name: 'Grant a role' });
    expect(within(dialog).getByRole('combobox', { name: 'Subject 1 kind' })).toHaveValue('Group');
    expect(within(dialog).getByRole('textbox', { name: 'Subject 1 name' })).toHaveValue('example/platform');
    expect(mutations(state)).toEqual([]);
  });

  it('says when there is no test result, and disables the test of a provider that is not ready', async () => {
    renderAdmin({ path: '/admin/identity-providers/corp' });
    expect(await screen.findByText('No test result yet.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /Test sign-in/ })).toBeDisabled();
    expect(screen.queryByRole('link', { name: /Test sign-in/ })).not.toBeInTheDocument();
  });

  it('offers no test sign-in where the provider does not come back to', async () => {
    const state = createMockState();
    state.auth.methods = { ...sessionMethods(), identityProvidersAt: 'http://127.0.0.1:3000' };
    renderAdmin({ path: '/admin/identity-providers/google', state });
    expect(await screen.findByRole('link', { name: 'http://127.0.0.1:3000' })).toHaveAttribute('href', 'http://127.0.0.1:3000/');
    expect(screen.getByRole('button', { name: /Test sign-in/ })).toBeDisabled();
    expect(screen.queryByRole('link', { name: /Test sign-in/ })).not.toBeInTheDocument();
  });

  it('says when a provider does not exist', async () => {
    renderAdmin({ path: '/admin/identity-providers/nope' });
    expect(await screen.findByText('Identity provider not found')).toBeInTheDocument();
  });

  it('offers no test sign-in without access.manage', async () => {
    const state = createMockState();
    renderAdmin({ path: '/admin/identity-providers/google', state, overrides: [accessReadOnly(state)] });
    expect(await screen.findByText('A test sign-in needs access.manage (role user-admin).')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /Test sign-in/ })).not.toBeInTheDocument();
    expect(screen.queryByTestId('test-result')).not.toBeInTheDocument();
    expect(state.requests.some((r) => r.path.endsWith('/test'))).toBe(false);
  });
});
