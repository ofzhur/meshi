// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { startNamespace, writableNamespaces } from './accountForm';

const info = { defaultNamespace: 'default', namespaces: ['lab', 'default', 'team-b'] };

describe('namespaces for a new account', () => {
  it('offers every known namespace to a principal with accounts.write in all', () => {
    expect(writableNamespaces({ all: true, names: [] }, info)).toEqual(['default', 'lab', 'team-b']);
    expect(writableNamespaces({ all: true, names: [] }, { defaultNamespace: 'meshi', namespaces: [] })).toEqual(['meshi']);
  });

  it('offers only the namespaces where accounts.write is held', () => {
    expect(writableNamespaces({ all: false, names: ['lab'] }, info)).toEqual(['lab']);
  });

  it('starts in the namespace shown, else the default, else the first allowed', () => {
    const all = { all: true, names: [] };
    expect(startNamespace('lab', all, info)).toBe('lab');
    expect(startNamespace('', all, info)).toBe('default');
    const lab = { all: false, names: ['lab', 'team-b'] };
    expect(startNamespace('team-b', lab, info)).toBe('team-b');
    expect(startNamespace('default', lab, info)).toBe('lab');
    expect(startNamespace('', lab, info)).toBe('lab');
    expect(startNamespace('', { all: false, names: ['default', 'lab'] }, info)).toBe('default');
  });
});
