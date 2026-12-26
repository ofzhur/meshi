// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The hosts page keeps its filters and sort order in the URL, so a view
// can be shared: /?namespace=default&phase=Available,Maintenance&q=fsn1&sort=-memory

import type { HostFilters } from '../api/types';

export type ListFilterKey = 'phase' | 'provider' | 'location' | 'power' | 'acquisition' | 'disks' | 'rescue';
export type TextFilterKey = 'account' | 'q' | 'selector';

const LIST_KEYS: ListFilterKey[] = ['phase', 'provider', 'location', 'power', 'acquisition', 'disks', 'rescue'];
const TEXT_KEYS: TextFilterKey[] = ['account', 'q', 'selector'];

/** The page's own filters: everything but the namespace (the app's). */
export type PageFilters = Omit<HostFilters, 'namespace'>;

function splitList(v: string | null): string[] {
  return (v ?? '')
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);
}

/** Reads the filters of the URL's query. */
export function filtersFromParams(params: URLSearchParams): PageFilters {
  const f: PageFilters = {};
  for (const k of TEXT_KEYS) {
    const v = params.get(k);
    if (v) f[k] = v;
  }
  for (const k of LIST_KEYS) {
    const v = splitList(params.get(k));
    if (v.length) f[k] = v;
  }
  return f;
}

/** Writes filters into a copy of the query, keeping its other parameters. */
export function filtersToParams(filters: PageFilters, base: URLSearchParams): URLSearchParams {
  const p = new URLSearchParams(base);
  for (const k of TEXT_KEYS) {
    const v = filters[k];
    if (v) p.set(k, v);
    else p.delete(k);
  }
  for (const k of LIST_KEYS) {
    const v = filters[k] ?? [];
    if (v.length) p.set(k, v.join(','));
    else p.delete(k);
  }
  return p;
}

/** The number of filters set (search included). */
export function activeFilterCount(filters: PageFilters): number {
  return (
    TEXT_KEYS.filter((k) => Boolean(filters[k])).length + LIST_KEYS.filter((k) => (filters[k] ?? []).length > 0).length
  );
}

export interface SortSpec {
  id: string;
  desc: boolean;
}

/** Reads "name" or "-memory" (descending). */
export function sortFromParam(v: string | null): SortSpec[] {
  if (!v) return [];
  return v
    .split(',')
    .filter(Boolean)
    .map((s) => (s.startsWith('-') ? { id: s.slice(1), desc: true } : { id: s, desc: false }));
}

export function sortToParam(sort: SortSpec[]): string {
  return sort.map((s) => (s.desc ? `-${s.id}` : s.id)).join(',');
}

/** Toggles a value in a list filter. */
export function toggleValue(list: string[] | undefined, value: string): string[] {
  const cur = list ?? [];
  return cur.includes(value) ? cur.filter((v) => v !== value) : [...cur, value];
}
