// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { isSystemLabel, labelPatch, splitLabels, userLabels, validateLabelKey, validateLabelValue } from './labels';

describe('isSystemLabel', () => {
  it('matches meshi keys as api/v1alpha1.IsSystemLabel does', () => {
    expect(isSystemLabel('meshi.zhurko.de/account')).toBe(true);
    expect(isSystemLabel('meshi.zhurko.de')).toBe(true);
    expect(isSystemLabel('sub.meshi.zhurko.de/x')).toBe(true);
    expect(isSystemLabel('role')).toBe(false);
    expect(isSystemLabel('example.com/meshi.zhurko.de')).toBe(false);
    expect(isSystemLabel('notmeshi.zhurko.de/x')).toBe(false);
  });
});

describe('label validation', () => {
  it('accepts Kubernetes label keys', () => {
    expect(validateLabelKey('role')).toBeNull();
    expect(validateLabelKey('example.com/team')).toBeNull();
    expect(validateLabelKey('A_b.c-D')).toBeNull();
  });
  it('refuses bad keys with a reason', () => {
    expect(validateLabelKey('')).toMatch(/required/);
    expect(validateLabelKey('a/b/c')).toMatch(/one "\/"/);
    expect(validateLabelKey('Example.com/x')).toMatch(/DNS subdomain/);
    expect(validateLabelKey('-x')).toMatch(/start and end/);
    expect(validateLabelKey('x'.repeat(64))).toMatch(/63/);
    expect(validateLabelKey('meshi.zhurko.de/account')).toMatch(/meshi's own/);
  });
  it('checks values', () => {
    expect(validateLabelValue('')).toBeNull();
    expect(validateLabelValue('worker-1')).toBeNull();
    expect(validateLabelValue('has space')).not.toBeNull();
    expect(validateLabelValue('v'.repeat(64))).toMatch(/63/);
  });
});

describe('labelPatch', () => {
  const before = { 'meshi.zhurko.de/account': 'robot-main', role: 'worker', env: 'prod', old: 'x' };
  it('sets changed and new keys and nulls removed ones', () => {
    const after = { role: 'control-plane', env: 'prod', zone: 'a' };
    expect(labelPatch(userLabels(before), after)).toEqual({ role: 'control-plane', zone: 'a', old: null });
  });
  it('never touches system labels', () => {
    expect(labelPatch(before, { role: 'worker', env: 'prod', old: 'x' })).toEqual({});
    expect(labelPatch(before, { ...before, 'meshi.zhurko.de/account': 'other' })).toEqual({});
  });
  it('is empty when nothing changed', () => {
    expect(labelPatch({ a: '1' }, { a: '1' })).toEqual({});
  });
});

describe('splitLabels', () => {
  it('separates and sorts', () => {
    expect(splitLabels({ z: '1', 'meshi.zhurko.de/provider': 'p', a: '2' })).toEqual({
      system: [['meshi.zhurko.de/provider', 'p']],
      user: [
        ['a', '2'],
        ['z', '1'],
      ],
    });
  });
});
