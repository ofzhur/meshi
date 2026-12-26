// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { HostDetail } from '../api/types';
import { acquisitionSetting, looked } from './fixtures';
import { createMockState, syncAcquisition, type MockState } from './mockApi';

/** The name of a host of the fleet: web-01 is the first. */
export const fleetHost = (n: number) => `robot-main-24000${String(n).padStart(2, '0')}`;

/**
 * Servers web-01 and so on of the account robot-main, which requires the rescue
 * system: Pending, as none of them waits there. Each has what a look found on its
 * disks, or nothing where nobody looked (null); change says what else is
 * different of one.
 */
export function requiredFleet(disks: (Parameters<typeof looked>[0] | null)[], change: (h: HostDetail, i: number) => Partial<HostDetail> = () => ({})): MockState {
  const state = createMockState();
  const model = state.hosts.find((h) => h.name === 'robot-main-2345678')!;
  const account = state.accounts.find((a) => a.name === 'robot-main')!;
  account.hosts = disks.length;
  account.acquisition = acquisitionSetting({ enabled: true, enabledSince: '2026-12-10T10:00:00Z' }, { required: true, movesAnHour: 13, syncRequestsAnHour: 41 });
  state.hosts = disks.map((found, i) => {
    const no = String(i + 1).padStart(2, '0');
    const h: HostDetail = {
      ...structuredClone(model),
      name: fleetHost(i + 1),
      serverID: `24000${no}`,
      serverName: `web-${no}`,
      ipv4: `192.0.2.${i + 1}`,
      acquisition: { state: 'acquired', message: '', arrival: '' },
    };
    if (found) {
      const { summary, answer } = looked(found);
      h.disks = summary;
      state.disks[`default/${h.name}`] = answer;
    }
    return Object.assign(h, change(h, i));
  });
  syncAcquisition(state, 'default', 'robot-main');
  return state;
}
