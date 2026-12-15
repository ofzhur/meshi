// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { compareHosts, compareHostTitles, hostLabel, hostTitle, showsObjectName, type HostNames } from './host';

const host = (namespace: string, name: string, serverName: string): HostNames => ({ namespace, name, serverName });

describe('hostTitle', () => {
  it("is the server's name", () => {
    const h = host('default', 'robot-main-2345678', 'worker-07');
    expect(hostTitle(h)).toBe('worker-07');
    expect(showsObjectName(h)).toBe(true);
    expect(hostLabel(h)).toBe('worker-07 (robot-main-2345678)');
  });

  it("is the object's name where the server's name is empty", () => {
    const h = host('default', 'robot-main-2345610', '');
    expect(hostTitle(h)).toBe('robot-main-2345610');
    expect(showsObjectName(h)).toBe(false);
    expect(hostLabel(h)).toBe('robot-main-2345610');
  });

  it("takes a server's name as it is, also where it is the server's number", () => {
    // A Robot server without a name: meshi's Robot provider reports its
    // number as its name, and kubectl's SERVER column shows the same.
    expect(hostTitle(host('default', 'robot-main-2345610', '2345610'))).toBe('2345610');
  });

  it('keeps the case and characters of the name the ISP has', () => {
    expect(hostTitle(host('default', 'robot-main-1', 'DB server #1'))).toBe('DB server #1');
  });
});

describe('compareHosts', () => {
  it('orders by namespace, then title ignoring case, then object name', () => {
    const hosts = [
      host('team-b', 'cloud-b-6', 'aaa'),
      host('default', 'robot-main-1', 'Web-2'),
      host('default', 'cloud-main-2', 'web-1'),
      host('default', 'cloud-b-3', 'web-1'),
      host('default', 'robot-main-4', '4'),
      host('default', 'a-acct-5', ''),
    ];
    expect(hosts.slice().sort(compareHosts).map((h) => `${h.namespace}/${h.name}`)).toEqual([
      'default/robot-main-4',
      'default/a-acct-5',
      'default/cloud-b-3',
      'default/cloud-main-2',
      'default/robot-main-1',
      'team-b/cloud-b-6',
    ]);
  });

  it('leaves the namespace out of the title order', () => {
    expect(compareHostTitles(host('z', 'a-1', 'alpha'), host('a', 'b-1', 'beta'))).toBeLessThan(0);
    expect(compareHosts(host('z', 'a-1', 'alpha'), host('a', 'b-1', 'beta'))).toBeGreaterThan(0);
  });
});
