// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// A claimed host that is given back: meshi stops the cluster's system, erases
// what it left on the disks or switches the server off, and ends the claim
// (docs/hosts.md, "Giving a claimed host back").

import type { HostDetail, HostGiveBack } from '../api/types';
import { clockTime } from './install';

type GivenBack = Pick<HostDetail, 'consumer' | 'giveBack'>;

/** Whether a claimed host is being given back: how the last give-back ended stays in the answer. */
export function isGivenBack(host: GivenBack): boolean {
  return host.consumer !== null && Boolean(host.giveBack) && host.giveBack?.state !== 'Ended';
}

/** How much was erased: "31 %", rounded down; '' while nothing is known of it. */
function percent({ done, total }: HostGiveBack): string {
  return total > 0 ? `${Math.floor(Math.min(done / total, 1) * 100)} %` : '';
}

/** How far the give-back of a claimed host is, for the line under who claimed it; '' for one that is not given back. */
export function giveBackLine(host: GivenBack): string {
  const g = host.giveBack;
  if (!g || !isGivenBack(host)) return '';
  switch (g.state) {
    case 'Erasing':
      return ['being erased', percent(g)].filter(Boolean).join(', ');
    case 'Waiting': {
      const again = clockTime(g.nextAt);
      // (an erase that never began has no size)
      if (again) return `${g.total > 0 ? 'erasing' : 'giving it back'} failed, tries again at ${again}: ${g.message}`;
      return `to be given back: ${g.message}`;
    }
  }
  return `being given back: ${g.message || "the cluster's system is being stopped"}`;
}
