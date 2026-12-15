// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// A host's price and the date its server came, as the API shows them:
// the price set by hand wins over the ISP's, the date set by hand over
// the day meshi first saw the server. Both are marked "yours".

import type { Host, Price } from '../api/types';
import { formatDate, formatPrice } from './format';
import { providerInfo } from './providers';

/** The UTC date of a host's firstSeen, YYYY-MM-DD; null without one. */
export function firstSeenDate(h: Pick<Host, 'firstSeen'>): string | null {
  if (!h.firstSeen) return null;
  const t = new Date(h.firstSeen);
  return Number.isNaN(t.getTime()) ? null : t.toISOString().slice(0, 10);
}

/** What the ISP says of a host's price: "Hetzner Cloud says €0.0063/h", "Hetzner Robot states no price". */
export function ispPriceText(h: Pick<Host, 'providerPrice' | 'provider' | 'kind'>): string {
  const isp = providerInfo(h.provider, h.kind).label;
  return h.providerPrice ? `${isp} says ${formatPrice(h.providerPrice)}` : `${isp} states no price`;
}

/** Where a host's price comes from, for titles; "" without a price. */
export function priceHelp(h: Pick<Host, 'price' | 'providerPrice' | 'provider' | 'kind'>): string {
  if (!h.price) return '';
  if (h.price.source === 'manual') return `Set by hand; ${ispPriceText(h)}`;
  return `As ${providerInfo(h.provider, h.kind).label} states it; a price you set wins over it`;
}

/** Where a host's since comes from, for titles; "" without one. */
export function sinceHelp(h: Pick<Host, 'since' | 'sinceSource' | 'firstSeen'>): string {
  if (!h.since) return '';
  if (h.sinceSource === 'manual') {
    const first = firstSeenDate(h);
    return first ? `Set by hand; first seen ${formatDate(first)}` : 'Set by hand';
  }
  return 'The day a listing first had the server (UTC); a date you set wins over it';
}

/** A price's amount as a person types it: "39.00", "0.0063". */
export function amountText(p: Pick<Price, 'amount'> | null | undefined): string {
  if (!p) return '';
  const s = String(p.amount);
  return (s.split('.')[1] ?? '').length < 2 ? p.amount.toFixed(2) : s;
}
