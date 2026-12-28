// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The way to a terminal on the host's page, and the ssh command for everybody.

import { screen, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it, vi } from 'vitest';
import type { HostDetail, Info } from '../../api/types';
import { createMockState, VIEWER_TOKEN, type MockState } from '../../test/mockApi';
import { sshOf } from '../../test/mockTerminal';
import { renderApp } from '../../test/render';
import { forgetPress, pressedFor } from '../../terminal/pressed';

const HOST = 'robot-main-2345678';

function stateWith(change: Partial<HostDetail>, terminal = true): MockState {
  const state = createMockState();
  state.terminal = terminal;
  Object.assign(state.hosts.find((h) => h.name === HOST)!, { ssh: sshOf(), ...change });
  return state;
}

type Options = Parameters<typeof renderApp>[0];

async function openHost(state: MockState, opts: Options = { signedInAs: 'alice' }) {
  const r = renderApp({ path: `/hosts/default/${HOST}`, state, ...opts });
  await screen.findByRole('heading', { level: 1, name: 'worker-07' });
  return r;
}

describe('the button Terminal', () => {
  it('opens the page of its own in a new tab, next to Inspect', async () => {
    await openHost(stateWith({}));
    const link = screen.getByRole('link', { name: 'Terminal' });
    expect(link).toHaveAttribute('href', `/hosts/default/${HOST}/terminal`);
    expect(link).toHaveAttribute('target', '_blank');
    expect(link).toHaveAttribute('rel', 'noopener');
    expect(screen.getByRole('button', { name: 'Inspect' }).nextElementSibling).toBe(link);
  });

  it('tells the page that it was pressed, for this host: only then a shell opens there without a click', async () => {
    const { user } = await openHost(stateWith({}));
    const link = screen.getByRole('link', { name: 'Terminal' });
    // Nothing here follows a link into another tab.
    link.addEventListener('click', (e) => e.preventDefault());
    expect(pressedFor()).toBe('');
    await user.click(link);
    expect(pressedFor()).toBe(`default/${HOST}`);
    forgetPress();
    await user.pointer({ keys: '[MouseMiddle]', target: link });
    expect(pressedFor()).toBe(`default/${HOST}`);
  });

  it('is there for a server without SSH, and for one whose key meshi does not know: the page says more', async () => {
    const { unmount } = await openHost(stateWith({ ssh: sshOf({ terminalProblem: 'no-ssh', terminalMessage: 'Talos has no SSH.' }) }));
    expect(screen.getByRole('link', { name: 'Terminal' })).toBeInTheDocument();
    unmount();
    await openHost(stateWith({ ssh: sshOf({ hostKey: '', lookedAt: false }) }));
    expect(screen.getByRole('link', { name: 'Terminal' })).toBeInTheDocument();
  });

  it.each([
    ['operation', 'An install, asked for by alice, is under way: wait for it', /asked for by alice, is under way/],
    ['half-written', 'An install did not finish: install again or release it', /install again or release it/],
    ['no-ipv4', 'The host has no IPv4 address', /no IPv4 address/],
    ['no-login', 'x', /^The account has no/],
  ] as const)('is grey with the reason where none can open: %s', async (terminalProblem, terminalMessage, reason) => {
    await openHost(stateWith({ ssh: sshOf({ terminalProblem, terminalMessage }) }));
    const button = screen.getByRole('button', { name: 'Terminal' });
    expect(button).toBeDisabled();
    expect(button).toHaveAttribute('title', expect.stringMatching(reason));
    expect(screen.queryByRole('link', { name: 'Terminal' })).not.toBeInTheDocument();
  });

  it.each<[string, MockState, Options]>([
    ['terminals are off', stateWith({}, false), { signedInAs: 'alice' }],
    ['the person may not', stateWith({}), { signedInAs: 'bob' }],
    ['the person is an operator elsewhere', stateWith({}), { signedInAs: 'otto' }],
    ['it is a shared token', stateWith({}), {}],
    ['it is a shared token that only reads', stateWith({}), { token: VIEWER_TOKEN }],
    ['the host is in the archive', stateWith({ phase: 'Archived', ssh: null }), { signedInAs: 'alice' }],
    ['an older meshi says nothing of the login', stateWith({ ssh: undefined }), { signedInAs: 'alice' }],
  ])('is not there where %s', async (_, state, opts) => {
    await openHost(state, opts);
    expect(screen.queryByRole('link', { name: 'Terminal' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Terminal' })).not.toBeInTheDocument();
  });

  it('is not there for an operator, who inspects all the same', async () => {
    const state = stateWith({});
    state.auth.users.find((u) => u.name === 'otto')!.roles = [{ role: 'operator', namespaces: ['default'], bindings: ['operator-binding'] }];
    await openHost(state, { signedInAs: 'otto' });
    expect(screen.getByRole('button', { name: 'Inspect' })).toBeEnabled();
    expect(screen.queryByRole('link', { name: 'Terminal' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Terminal' })).not.toBeInTheDocument();
  });

  it('is not there with an older meshi, whose info has no word on terminals', async () => {
    await openHost(stateWith({}), {
      signedInAs: 'alice',
      overrides: [
        http.get('*/api/v1/info', () =>
          HttpResponse.json<Partial<Info>>({ version: 'v0.1.0-rc.5', role: 'admin', readOnly: false, namespaces: ['default'], defaultNamespace: 'default' }),
        ),
      ],
    });
    expect(screen.queryByRole('link', { name: 'Terminal' })).not.toBeInTheDocument();
  });
});

describe('the ssh command', () => {
  it.each<[string, Options]>([
    ['an admin', { signedInAs: 'alice' }],
    ['somebody who only reads', { signedInAs: 'bob' }],
    ['a shared token', { token: VIEWER_TOKEN }],
  ])('is there for %s, also while terminals are off', async (_, opts) => {
    await openHost(stateWith({ ssh: sshOf({ port: 2222 }) }, false), opts);
    const row = screen.getByTestId('ssh-command');
    expect(row).toHaveTextContent('ssh -p 2222 root@192.0.2.78');
    expect(within(row).getByRole('button', { name: /copy/i })).toBeEnabled();
  });

  it('goes into the clipboard as it stands there', async () => {
    vi.stubGlobal('isSecureContext', true);
    const { user } = await openHost(stateWith({}));
    await user.click(within(screen.getByTestId('ssh-command')).getByRole('button', { name: /copy/i }));
    await expect(navigator.clipboard.readText()).resolves.toBe('ssh root@192.0.2.78');
    vi.unstubAllGlobals();
  });

  it('is only user and address where a shell would read something else', async () => {
    await openHost(stateWith({ ssh: sshOf({ user: '-oProxyCommand=id' }) }));
    const row = screen.getByTestId('ssh-command');
    expect(row).toHaveTextContent('-oProxyCommand=id on 192.0.2.78, port 22');
    expect(within(row).queryByRole('button')).not.toBeInTheDocument();
  });

  it('is not there without an address, and with an older meshi', async () => {
    const { unmount } = await openHost(stateWith({ ssh: sshOf({ address: '', terminalProblem: 'no-ipv4' }) }));
    expect(screen.queryByTestId('ssh-command')).not.toBeInTheDocument();
    unmount();
    await openHost(stateWith({ ssh: undefined }));
    expect(screen.queryByTestId('ssh-command')).not.toBeInTheDocument();
  });
});
