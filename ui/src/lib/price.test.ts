// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { Price } from '../api/types';
import { amountText, firstSeenDate, ispPriceText, priceHelp, sinceHelp } from './price';

const isp: Price = { amount: 0.0063, currency: 'EUR', period: 'hour', source: 'provider' };
const yours: Price = { amount: 4.6, currency: 'EUR', period: 'month', source: 'manual' };
const cloud = { provider: 'hetzner-cloud', kind: 'cloud' };
const robot = { provider: 'hetzner-robot', kind: 'bare-metal' };

describe('firstSeenDate', () => {
  it('is the UTC date of first seen', () => {
    expect(firstSeenDate({ firstSeen: '2026-12-01T09:00:00Z' })).toBe('2026-12-01');
    expect(firstSeenDate({ firstSeen: '2026-12-01T23:30:00-02:00' })).toBe('2026-12-02');
    expect(firstSeenDate({ firstSeen: null })).toBeNull();
    expect(firstSeenDate({ firstSeen: 'no time' })).toBeNull();
  });
});

describe('price help', () => {
  it("says what the ISP states beside a price set by hand", () => {
    expect(ispPriceText({ ...cloud, providerPrice: isp })).toBe('Hetzner Cloud says €0.0063/h');
    expect(ispPriceText({ ...robot, providerPrice: null })).toBe('Hetzner Robot states no price');
    expect(priceHelp({ ...cloud, price: yours, providerPrice: isp })).toBe('Set by hand; Hetzner Cloud says €0.0063/h');
    expect(priceHelp({ ...robot, price: yours, providerPrice: null })).toBe('Set by hand; Hetzner Robot states no price');
  });

  it("says that the ISP's price gives way to one set by hand", () => {
    expect(priceHelp({ ...cloud, price: isp, providerPrice: isp })).toBe(
      'As Hetzner Cloud states it; a price you set wins over it',
    );
    expect(priceHelp({ ...robot, price: null, providerPrice: null })).toBe('');
  });

  it('writes an amount as a person types it', () => {
    expect(amountText(yours)).toBe('4.60');
    expect(amountText(isp)).toBe('0.0063');
    expect(amountText({ amount: 39 })).toBe('39.00');
    expect(amountText(null)).toBe('');
  });
});

describe('since help', () => {
  it('says where a date comes from', () => {
    expect(sinceHelp({ since: '2023-06-15', sinceSource: 'manual', firstSeen: '2026-12-01T09:00:00Z' })).toBe(
      'Set by hand; first seen Dec 1, 2026',
    );
    expect(sinceHelp({ since: '2023-06-15', sinceSource: 'manual', firstSeen: null })).toBe('Set by hand');
    expect(sinceHelp({ since: '2026-12-01', sinceSource: 'firstSeen', firstSeen: '2026-12-01T09:00:00Z' })).toBe(
      'The day a listing first had the server (UTC); a date you set wins over it',
    );
    expect(sinceHelp({ since: null, sinceSource: '', firstSeen: null })).toBe('');
  });
});
