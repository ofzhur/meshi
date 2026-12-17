// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { ApiError } from '../api/client';
import { archsText, checkProfileName, profileProblems, withoutName } from './profiles';

describe('withoutName', () => {
  it('drops the top-level name line alone and keeps everything else', () => {
    const yaml = '# the profile\nname: debian-13 # its name\nos: debian-13\nusers:\n  - name: ops\n# name: in a comment\n';
    expect(withoutName(yaml)).toBe('# the profile\nos: debian-13\nusers:\n  - name: ops\n# name: in a comment\n');
  });

  it('leaves a text without one as it is', () => {
    const yaml = 'os: debian-13\nusers:\n  - name: ops\n';
    expect(withoutName(yaml)).toBe(yaml);
    expect(withoutName('os: debian-13\nname: last')).toBe('os: debian-13\n');
    expect(withoutName('name: x\r\nos: debian-13\r\n')).toBe('os: debian-13\r\n');
  });
});

describe('profileProblems', () => {
  const problems = (message: string) => profileProblems(new ApiError(422, 'invalid', message));

  it("keeps ump's message whole, whatever it holds", () => {
    expect(problems('yaml: line 3: the field colour is unknown; name: "a" is not the name')).toEqual({
      yaml: 'line 3: the field colour is unknown; name: "a" is not the name',
    });
  });

  it('keeps the other fields apart', () => {
    expect(problems('namespace: is not watched; yaml: the profile is empty')).toEqual({
      namespace: 'is not watched',
      yaml: 'the profile is empty',
    });
    expect(problems('name: is required')).toEqual({ name: 'is required' });
    expect(problems('something else')).toEqual({});
  });
});

it('checks the name of a profile as an object name', () => {
  expect(checkProfileName('debian-13.web')).toBeNull();
  expect(checkProfileName('')).toBe('is required');
  expect(checkProfileName('Debian')).toMatch(/lower-case/);
  expect(checkProfileName('a'.repeat(254))).toMatch(/253/);
});

it('says when the architectures are not known', () => {
  expect(archsText(['amd64', 'arm64'])).toBe('amd64, arm64');
  expect(archsText([])).toBe('unknown');
});
