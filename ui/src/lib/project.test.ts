// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { AUTHOR, PROJECT_URL, releaseURL } from './project';

describe('project', () => {
  it('links a release to its tag', () => {
    expect(releaseURL('v0.1.0')).toBe('https://github.com/ofzhur/meshi/releases/tag/v0.1.0');
    expect(releaseURL('v1.12.3')).toBe(`${PROJECT_URL}/releases/tag/v1.12.3`);
    expect(releaseURL('v0.1.0-rc.1')).toBe(`${PROJECT_URL}/releases/tag/v0.1.0-rc.1`);
  });

  it('links no build that is not a release', () => {
    for (const v of ['dev', '', 'abc1234', '0.1.0', 'v0.1', 'v0.1.0-3-gabc1234', 'v0.1.0-rc.1-2-gabc1234', 'v0.1.0-dirty', 'v0.1.0-3-gabc1234-dirty', 'v0.1.0/../x']) {
      expect(releaseURL(v), v).toBeNull();
    }
  });

  it('names the project and its author, and no address', () => {
    expect(PROJECT_URL).toBe('https://github.com/ofzhur/meshi');
    expect(AUTHOR).toBe('Oleg Zhurko');
    expect(AUTHOR).not.toContain('@');
  });
});
