// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { providerTypes } from '../test/fixtures';
import { byProviderLabel, PROVIDERS, productOf, providerInfo, providerLabel } from './providers';

describe('providers', () => {
  it('names the ISP and its product', () => {
    expect(providerLabel('hetzner-robot')).toBe('Hetzner Robot');
    expect(providerLabel('hetzner-cloud')).toBe('Hetzner Cloud');
    expect(providerInfo('hetzner-robot')).toEqual({ isp: { name: 'Hetzner', monogram: 'H' }, product: 'Robot', label: 'Hetzner Robot' });
    // A host's kind changes nothing for a type with one product.
    expect(providerLabel('hetzner-cloud', 'bare-metal')).toBe('Hetzner Cloud');
  });

  it('shows an unknown type as itself, without an ISP', () => {
    expect(providerInfo('acme-metal')).toEqual({ isp: null, product: '', label: 'acme-metal' });
    expect(providerLabel('')).toBe('unknown');
    // Keys every object has are not providers.
    expect(providerInfo('toString').isp).toBeNull();
    expect(providerLabel('constructor')).toBe('constructor');
  });

  it('has an entry for every type of the fixtures', () => {
    for (const t of providerTypes) expect(providerInfo(t.name).isp, t.name).not.toBeNull();
  });

  it('gives every ISP a mark of its own and no logo yet', () => {
    const isps = [...new Set(Object.values(PROVIDERS).map((p) => p.isp))];
    const monograms = isps.map((isp) => isp.monogram);
    // An initial or two (docs/brand.md): the smallest badge is 16 px wide.
    for (const m of monograms) expect(m).toMatch(/^[A-Za-z0-9]{1,2}$/);
    // One ISP, one mark: two ISPs never share a monogram.
    expect(new Set(monograms).size).toBe(isps.length);
    expect(new Set(isps.map((isp) => isp.name)).size).toBe(isps.length);
    // A logo comes only where the ISP's terms allow it (docs/brand.md).
    for (const isp of isps) expect(isp.logo).toBeUndefined();
  });

  it('picks the product by the host kind for a type that lists several kinds', () => {
    const mixed = { isp: { name: 'Example', monogram: 'Ex' }, product: 'Servers', productByKind: { 'bare-metal': 'Metal', cloud: 'Compute' } };
    expect(productOf(mixed, 'bare-metal')).toBe('Metal');
    expect(productOf(mixed, 'cloud')).toBe('Compute');
    expect(productOf(mixed, 'other')).toBe('Servers');
    expect(productOf(mixed, 'toString')).toBe('Servers');
    expect(productOf(mixed)).toBe('Servers');
  });

  it('orders account types by their names', () => {
    expect(byProviderLabel(['hetzner-robot', 'zeta', 'hetzner-cloud', 'acme'])).toEqual([
      'acme',
      'hetzner-cloud',
      'hetzner-robot',
      'zeta',
    ]);
    expect(byProviderLabel(new Set(['hetzner-robot', 'hetzner-cloud']))).toEqual(['hetzner-cloud', 'hetzner-robot']);
  });
});
