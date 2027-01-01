// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { HostDetail } from '../api/types';

/**
 * What is wrong with the claim on a host that nobody cares for, in meshi's words: its machine is gone, and the server may still run.
 * '' for every other host. meshi keeps the condition only while it is false, and only on claimed hosts.
 */
export function claimWithoutMachine(host: Pick<HostDetail, 'consumer' | 'conditions'>): string {
  if (host.consumer === null) return '';
  return host.conditions.find((c) => c.type === 'ConsumerFound' && c.status === 'False')?.message ?? '';
}
