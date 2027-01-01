// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What the API says and refuses of a claimed host that is given back
// (internal/apiserver/give_back.go).

import type { HostAction, HostDetail, HostGiveBack } from '../api/types';
import { isGivenBack } from '../lib/giveBack';
import { hostTitle } from '../lib/host';
import { apiError } from './mockAuth';

/** The give-back of a host whose disks are erased by now to 31 %, unless g says otherwise. */
export function giveBack(g: Partial<HostGiveBack> = {}): HostGiveBack {
  return {
    consumer: { namespace: 'default', name: 'md-0-abc' }, state: 'Erasing', stoppedAt: '2026-12-12T09:40:00Z', tries: 0, nextAt: null,
    done: 318_900_000_000, total: 1_024_000_000_000, message: '', ...g,
  };
}

/** As the API: nobody asks for a give-back, and nobody starts a server that is given back. */
export function giveBackRefusal(h: HostDetail, action: HostAction): Response | null {
  if (action === 'give-back') {
    return apiError(422, 'invalid', 'action: nobody asks for give-back but meshi itself, once spec.giveBack of a claimed host orders it (docs/hosts.md)');
  }
  if (!isGivenBack(h) || !['power-on', 'reboot', 'reset'].includes(action)) return null;
  return apiError(409, 'conflict', `${hostTitle(h)} is being given back, and ${action} would start the cluster's system on it again: ${h.giveBack?.state ?? ''}`);
}
