// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Link } from 'react-router';
import { useNotReady } from '../../api/notReady';
import { useAccounts } from '../../api/queries';
import type { Account } from '../../api/types';
import { plural } from '../../lib/format';
import { makeReadyPath } from '../../lib/makeReady';
import { useMultiNamespace, withNamespace } from '../../lib/namespace';
import { objectKey } from '../../lib/util';

/** How many accounts are named here; the accounts page has the same link for each. */
const SHOWN = 3;

/**
 * Says, for each account that requires the rescue system, how many of its hosts
 * are Pending because their servers do not wait there, and leads to the dialog
 * that moves them: whoever turned the setting on finds here what became of the
 * hosts. Only for whoever may move one of them, and while one of them can be.
 */
export function NotReadyNotice({ namespace }: { namespace: string }) {
  const multi = useMultiNamespace();
  const waiting = useNotReady(namespace, useAccounts(namespace).data?.items ?? []);
  if (waiting.length === 0) return null;
  const more = waiting.length - SHOWN;
  return (
    <section className="rounded-xl border border-accent/30 bg-accent-soft/50 px-4 py-3 text-sm" aria-label="Hosts that are not ready" data-testid="not-ready">
      <ul className="space-y-2">
        {waiting.slice(0, SHOWN).map(({ account, n }) => (
          <li key={objectKey(account)} className="flex flex-wrap items-baseline gap-x-4 gap-y-1">
            <span className="min-w-0 wrap-anywhere">
              {plural(n, 'host')} of{' '}
              <span className="font-medium">
                {multi && <span className="font-normal text-muted">{account.namespace}/</span>}
                {account.name}
              </span>{' '}
              {n === 1 ? 'is Pending: its server does' : 'are Pending: their servers do'} not wait in the rescue system.
            </span>
            <MakeReadyLink account={account} n={n} />
          </li>
        ))}
      </ul>
      {more > 0 && (
        <p className="mt-2 text-xs text-muted">
          And {plural(more, 'account')} more, on{' '}
          <Link to={withNamespace('/accounts', namespace)} className="text-accent-text hover:underline">
            the accounts page
          </Link>
          .
        </p>
      )}
    </section>
  );
}

/** Leads to the hosts of an account that are Pending for that, all selected, with the dialog open: nothing is asked for before somebody confirms it there. */
export function MakeReadyLink({ account, n }: { account: Pick<Account, 'namespace' | 'name'>; n: number }) {
  const multi = useMultiNamespace();
  return (
    <Link
      to={makeReadyPath({ namespace: multi ? account.namespace : '', account: account.name })}
      className="text-xs font-medium text-accent-text hover:underline"
      aria-label={`Make ${n === 1 ? 'it' : 'them'} ready for an install: the hosts of ${account.name}`}
    >
      Make {n === 1 ? 'it' : 'them'} ready for an install…
    </Link>
  );
}
