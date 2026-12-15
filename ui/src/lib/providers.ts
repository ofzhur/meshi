// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The ISPs and their products, by account type: what the UI writes for a
// provider ("Hetzner Robot") and the mark it draws next to it. Every type
// the server supports (v1alpha1.SupportedProviderTypes) needs an entry;
// ui/providers_test.go fails without one.

/** An ISP: its name and its mark. */
export interface Isp {
  /** The ISP's name, as it writes it. */
  name: string;
  /**
   * The letters of its mark, an initial or two: a neutral badge in
   * meshi's own colors, never the ISP's (docs/brand.md#isp-marks). Unique
   * among the ISPs.
   */
  monogram: string;
  /**
   * A bundled logo, drawn instead of the monogram. Empty until an ISP's
   * terms allow its logo; each one is recorded in THIRD_PARTY_NOTICES.md.
   */
  logo?: string;
}

/** What an account type lists. */
export interface ProviderEntry {
  isp: Isp;
  /** The ISP's product: "Robot". */
  product: string;
  /**
   * The product per host kind ("bare-metal", "cloud"), for account types
   * that list several kinds of servers; `product` for the others.
   */
  productByKind?: Readonly<Record<string, string>>;
}

const HETZNER: Isp = { name: 'Hetzner', monogram: 'H' };

/** The registry, by account type. */
export const PROVIDERS: Readonly<Record<string, ProviderEntry>> = {
  'hetzner-robot': { isp: HETZNER, product: 'Robot' },
  'hetzner-cloud': { isp: HETZNER, product: 'Cloud' },
};

/** A provider as the UI shows it. */
export interface ProviderInfo {
  /** The ISP; null for an account type the registry does not know. */
  isp: Isp | null;
  /** The product; "" for an unknown type. */
  product: string;
  /** "Hetzner Robot"; for an unknown type the type itself, or "unknown". */
  label: string;
}

/**
 * The ISP and product of an account type. With a host's kind, an account
 * type that lists several kinds of servers names the product of that kind.
 */
export function providerInfo(type: string, hostKind?: string): ProviderInfo {
  const entry = own(PROVIDERS, type);
  if (!entry) return { isp: null, product: '', label: type || 'unknown' };
  const product = productOf(entry, hostKind);
  return { isp: entry.isp, product, label: `${entry.isp.name} ${product}` };
}

/** The product of an entry for a host of a kind. */
export function productOf(entry: ProviderEntry, hostKind?: string): string {
  return (hostKind && entry.productByKind && own(entry.productByKind, hostKind)) || entry.product;
}

/** A record's own entry: "toString" is in every object. */
function own<T>(record: Readonly<Record<string, T>>, key: string): T | undefined {
  return Object.hasOwn(record, key) ? record[key] : undefined;
}

/** "Hetzner Robot": the ISP and its product. */
export function providerLabel(type: string, hostKind?: string): string {
  return providerInfo(type, hostKind).label;
}

/** Account types in the order of their labels. */
export function byProviderLabel(types: Iterable<string>): string[] {
  return [...types].sort((a, b) => providerLabel(a).localeCompare(providerLabel(b)) || a.localeCompare(b));
}
