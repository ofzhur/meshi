// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { render, screen, within } from '@testing-library/react';
import { http, HttpResponse } from 'msw';
import { describe, expect, it } from 'vitest';
import { info } from '../test/fixtures';
import { renderApp } from '../test/render';
import { ProjectCredit } from './ProjectCredit';

/** Links out of meshi open a new tab, with neither opener nor referrer. */
function expectOutLink(link: HTMLElement, href: string) {
  expect(link).toHaveAttribute('href', href);
  expect(link).toHaveAttribute('target', '_blank');
  expect(link.getAttribute('rel')?.split(' ')).toEqual(expect.arrayContaining(['noopener', 'noreferrer']));
  expect(link.querySelector('svg[aria-hidden="true"]')).not.toBeNull();
}

describe('ProjectCredit', () => {
  it('names the author and links the source and the release', () => {
    render(<ProjectCredit version="v0.1.0" />);
    const credit = screen.getByTestId('project-credit');
    expect(credit).toHaveTextContent(/^meshi v0\.1\.0 .*by Oleg Zhurko·Source on GitHub/);
    expectOutLink(screen.getByRole('link', { name: /^Source on GitHub/ }), 'https://github.com/ofzhur/meshi');
    expectOutLink(screen.getByRole('link', { name: /^v0\.1\.0/ }), 'https://github.com/ofzhur/meshi/releases/tag/v0.1.0');
    // Screen readers hear that the link opens a new tab.
    expect(screen.getByRole('link', { name: /^Source on GitHub/ })).toHaveAccessibleName('Source on GitHub (opens in a new tab)');
    // No address of anyone.
    expect(credit.textContent).not.toMatch(/@|mailto/);
    expect(credit.querySelector('a[href^="mailto:"]')).toBeNull();
  });

  it('shows a build that is not a release without a link', () => {
    render(<ProjectCredit version="v0.1.0-3-gabc1234" />);
    expect(screen.getByTestId('project-credit')).toHaveTextContent(/^meshi v0\.1\.0-3-gabc1234 by Oleg Zhurko·/);
    expect(screen.getAllByRole('link')).toHaveLength(1);
  });

  it('leaves the version out when it has none', () => {
    render(<ProjectCredit />);
    expect(screen.getByTestId('project-credit')).toHaveTextContent(/^meshi by Oleg Zhurko·Source on GitHub/);
    expect(screen.getAllByRole('link')).toHaveLength(1);
  });
});

describe('the footer', () => {
  it('is on every page, with the version that was asked for, and the header has none', async () => {
    const { user } = renderApp();
    expect(await screen.findByRole('heading', { name: 'Hosts', level: 1 })).toBeInTheDocument();
    const footer = screen.getByRole('contentinfo');
    expect(footer).toHaveTextContent(/^meshi v0\.1\.0-test .*by Oleg Zhurko/);
    expectOutLink(within(footer).getByRole('link', { name: /^Source on GitHub/ }), 'https://github.com/ofzhur/meshi');
    expect(within(screen.getByRole('banner')).queryByText(info().version)).not.toBeInTheDocument();

    await user.click(within(screen.getByRole('navigation', { name: 'Main' })).getByRole('link', { name: 'Accounts' }));
    expect(await screen.findByRole('heading', { name: 'Accounts', level: 1 })).toBeInTheDocument();
    expect(within(screen.getByRole('contentinfo')).getByRole('link', { name: /^Source on GitHub/ })).toBeInTheDocument();
  });

  it('links a release version to its release', async () => {
    renderApp({
      overrides: [http.get('*/api/v1/info', () => HttpResponse.json({ ...info(), version: 'v0.2.0' }))],
    });
    const footer = await screen.findByRole('contentinfo');
    expectOutLink(within(footer).getByRole('link', { name: /^v0\.2\.0/ }), 'https://github.com/ofzhur/meshi/releases/tag/v0.2.0');
  });
});
