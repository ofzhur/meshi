// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import {
  activeFilterCount,
  filtersFromParams,
  filtersToParams,
  sortFromParam,
  sortToParam,
  toggleValue,
} from './hostFilters';

describe('host filters in the URL', () => {
  it('reads filters, lists comma-separated', () => {
    const p = new URLSearchParams('namespace=default&q=fsn1&phase=Available,Maintenance&power=off&selector=role%3Dworker&x=1');
    expect(filtersFromParams(p)).toEqual({
      q: 'fsn1',
      phase: ['Available', 'Maintenance'],
      power: ['off'],
      selector: 'role=worker',
    });
  });

  it('writes filters and keeps other parameters', () => {
    const base = new URLSearchParams('namespace=lab&sort=-memory&q=old');
    const p = filtersToParams({ account: 'robot-main', phase: ['Missing'], q: '' }, base);
    expect(p.get('namespace')).toBe('lab');
    expect(p.get('sort')).toBe('-memory');
    expect(p.get('account')).toBe('robot-main');
    expect(p.get('phase')).toBe('Missing');
    expect(p.has('q')).toBe(false);
  });

  it('round-trips', () => {
    const f = { account: 'a', provider: ['hetzner-robot', 'hetzner-cloud'], location: ['fsn1-dc14'], acquisition: ['waiting', 'ruledOut'], disks: ['has-data', 'cannot-tell'], rescue: ['Ready', 'NoAnswer'], q: 'x', selector: 'a=b' };
    expect(filtersFromParams(filtersToParams(f, new URLSearchParams()))).toEqual(f);
  });

  it('counts the filters in use', () => {
    expect(activeFilterCount({})).toBe(0);
    expect(activeFilterCount({ q: 'x', phase: [], power: ['on'] })).toBe(2);
  });
});

describe('sort in the URL', () => {
  it('reads and writes ascending and descending columns', () => {
    expect(sortFromParam('-memory')).toEqual([{ id: 'memory', desc: true }]);
    expect(sortFromParam('name')).toEqual([{ id: 'name', desc: false }]);
    expect(sortFromParam(null)).toEqual([]);
    expect(sortToParam([{ id: 'price', desc: true }])).toBe('-price');
  });
});

describe('toggleValue', () => {
  it('adds and removes', () => {
    expect(toggleValue(undefined, 'a')).toEqual(['a']);
    expect(toggleValue(['a', 'b'], 'a')).toEqual(['b']);
  });
});
