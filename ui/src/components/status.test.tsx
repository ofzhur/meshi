// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import type * as Providers from '../lib/providers';
import { ProviderLabel, ProviderMark } from './status';

// One made-up ISP with a logo, for the logo slot; every other type is the
// real registry's.
vi.mock('../lib/providers', async (importOriginal) => {
  const real = await importOriginal<typeof Providers>();
  const logoIsp = { name: 'Example', monogram: 'Ex', logo: '/assets/example.svg' };
  return {
    ...real,
    providerInfo: (type: string, hostKind?: string) =>
      type === 'example-logo' ? { isp: logoIsp, product: 'Metal', label: 'Example Metal' } : real.providerInfo(type, hostKind),
  };
});

describe('ProviderLabel', () => {
  it('shows the mark and the ISP with its product', () => {
    render(<ProviderLabel type="hetzner-robot" kind="bare-metal" />);
    const label = screen.getByTestId('provider-label');
    expect(label).toHaveTextContent('Hetzner Robot');
    expect(label).toHaveAttribute('title', 'Account type hetzner-robot');
    expect(screen.getByText('Hetzner Robot')).toBeInTheDocument();
    // The mark is decoration: the text names the provider.
    const mark = screen.getByTestId('provider-mark');
    expect(mark).toHaveAttribute('aria-hidden', 'true');
    expect(mark).toHaveTextContent(/^H$/);
    // Drawn with meshi's own colors, not the ISP's or a phase's.
    expect(mark).toHaveClass('bg-surface-3', 'text-fg');
    expect(mark.className).not.toMatch(/\b(sky|rose|red|emerald|amber|violet)-/);
  });

  it('shows an unknown type as itself, with a generic mark', () => {
    render(<ProviderLabel type="acme-metal" />);
    expect(screen.getByTestId('provider-label')).toHaveTextContent(/^acme-metal$/);
    const mark = screen.getByTestId('provider-mark');
    expect(mark).toHaveTextContent('');
    expect(mark.querySelector('svg')).not.toBeNull();
  });

  it('says unknown without a type', () => {
    render(<ProviderLabel type="" />);
    const label = screen.getByTestId('provider-label');
    expect(label).toHaveTextContent('unknown');
    expect(label).not.toHaveAttribute('title');
  });
});

describe('ProviderMark', () => {
  it('draws only what meshi bundles', () => {
    const { container } = render(
      <>
        <ProviderMark type="hetzner-cloud" size="lg" />
        <ProviderMark type="hetzner-robot" size="md" />
      </>,
    );
    expect(container.querySelectorAll('img')).toHaveLength(0);
    for (const mark of screen.getAllByTestId('provider-mark')) expect(mark).toHaveTextContent('H');
  });

  it("draws an ISP's logo, where there is one, instead of its monogram", () => {
    const { container } = render(<ProviderMark type="example-logo" />);
    const img = container.querySelector('img');
    expect(img).toHaveAttribute('src', '/assets/example.svg');
    expect(img).toHaveAttribute('alt', '');
    expect(img?.getAttribute('src')).not.toMatch(/^https?:/);
    expect(screen.getByTestId('provider-mark')).not.toHaveTextContent('Ex');
  });
});
