// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useAuth } from '../auth/auth-context';
import { NOT_THERE, notMoved } from '../lib/makeReady';
import { newServerComes, newServerOff } from '../lib/newServers';
import { requiresRescue, rescueOf } from '../lib/rescueSetting';
import { useHosts } from './queries';
import type { Account } from './types';

export interface NotReady {
  account: Account;
  /** How many of its hosts are Pending while their servers do not wait in the rescue system. */
  n: number;
}

/**
 * Of accounts of a namespace, or of all (''), those that require the rescue
 * system and have hosts that are Pending because their servers do not wait
 * there: only those where the person may move servers, and one of these can be
 * moved. New servers that meshi moves there by itself do not count, unless they are off. However many
 * ask on a page, the hosts are read once.
 */
export function useNotReady(namespace: string, accounts: Account[]): NotReady[] {
  const { can } = useAuth();
  const asked = accounts.filter((a) => {
    const { NotThere, NoAnswer } = rescueOf(a).counts;
    return requiresRescue(a) && NotThere + NoAnswer > 0 && can('hosts.operate', a.namespace) && can('hosts.update', a.namespace);
  });
  const hosts = useHosts({ ...(namespace ? { namespace } : {}), ...NOT_THERE }, { enabled: asked.length > 0 });
  const listed = hosts.isPlaceholderData ? [] : (hosts.data?.items ?? []);
  return asked.flatMap((account) => {
    const theirs = listed.filter((h) => h.namespace === account.namespace && h.account === account.name && (!newServerComes(h) || newServerOff(h)));
    const may = { operate: true, update: true, writeAccount: can('accounts.write', account.namespace) };
    return theirs.some((h) => notMoved(h, account, may) === '') ? [{ account, n: theirs.length }] : [];
  });
}
