// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The servers of an account that are in the rescue system while its SSH key
// changes: they go on letting the old key in until they restart, and the API
// wants to hear that somebody knows (force).

import { ApiError, errorMessage } from '../../api/client';
import { useHosts } from '../../api/queries';
import type { Account, Host, InspectionInput } from '../../api/types';
import { mayNotHaveLeft, rescueUnknown, stillInRescue } from '../../lib/waiting';

export interface OldKeyServers {
  /** Those meshi knows to be in the rescue system: with one of them the API takes another key only with force. */
  there: Host[];
  /** Those that may be there: nobody knows, or nobody has seen that they left. */
  maybe: Host[];
  /** Reads them again. */
  refresh: () => void;
}

/** The servers of an account, archived ones too, that an old key opens or may open; nothing is read while asks is false. */
export function useOldKeyServers(account: Pick<Account, 'namespace' | 'name'>, asks: boolean): OldKeyServers {
  const of = { namespace: account.namespace, account: account.name };
  const hosts = useHosts(of, { enabled: asks });
  const archive = useHosts({ ...of, phase: ['Archived'] }, { enabled: asks });
  const all = asks ? [...(hosts.data?.items ?? []), ...(archive.data?.items ?? [])] : [];
  return {
    there: all.filter(stillInRescue),
    maybe: all.filter((h) => rescueUnknown(h) || mayNotHaveLeft(h)),
    refresh: () => void Promise.all([hosts.refetch(), archive.refetch()]),
  };
}

/** Whether a patch's inspection settings (undefined: they stay) give the account another key, or take its key away. */
export function changesKey(account: Pick<Account, 'inspection'>, next: InspectionInput | null | undefined): boolean {
  if (next === undefined) return false;
  const had = account.inspection?.sshKeySecret ?? '';
  if (next === null || next.sshPrivateKey === null) return had !== '';
  if (next.sshPrivateKey !== undefined) return true;
  if (next.existingSecret !== undefined) return next.existingSecret !== had;
  // left out, meshi makes one for settings that are new
  return account.inspection === null;
}

/** Whether a patch's inspection settings have a key that somebody gives: it may be one that the account had before. */
export function givesKey(next: InspectionInput | null | undefined): boolean {
  return (next?.sshPrivateKey ?? next?.existingSecret) !== undefined;
}

/**
 * Whether the API refused a change of the key because servers wait in the
 * rescue system: some that the dialog did not know of, as it sends force with
 * those it shows.
 */
function wantsForce(err: Error): boolean {
  return err instanceof ApiError && err.status === 409 && err.message.includes('send force: true');
}

/** What to say when a change of the key fails; servers are read again where the API knows more of them. */
export function keyChangeFailed(err: Error, servers: OldKeyServers): string {
  if (!wantsForce(err)) return errorMessage(err);
  servers.refresh();
  return 'Nothing changed: servers of this account wait in the rescue system by now. Read what another key means for them, then confirm it again.';
}
