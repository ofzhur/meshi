// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, KeyRound } from 'lucide-react';
import { Link } from 'react-router';
import { useNotReady } from '../../api/notReady';
import { RESCUE_STATES, type Account } from '../../api/types';
import { RESCUE_QUESTION, RescueAnswers } from '../../components/RescueQuestion';
import { TONE_DOT } from '../../components/ui/tones';
import { plural } from '../../lib/format';
import { useMultiNamespace, useNamespace } from '../../lib/namespace';
import { asksAboutRescue, countText, movesText, newServersText, rescueOf, rescueQuery, takesNewServers } from '../../lib/rescueSetting';
import { cn } from '../../lib/util';
import { RESCUE_TONE } from '../../lib/waiting';
import { MakeReadyLink } from '../hosts/NotReadyNotice';

/** When a server leaves the list of those that let an old key in. */
function seesRestart(account: Account): string {
  if (account.paused) return 'meshi does not look whether one restarted while the account is paused.';
  return 'meshi looks every 10 minutes whether one restarted, but not at an archived or missing host.';
}

/**
 * What the ISP's rescue system is to an account's servers, on its card: how
 * many of them are where, the way to the dialog that moves those there that are
 * to wait there, what keeps them from it although the account requires it, how
 * fast they get there, since when meshi moves a new one there by itself, which of
 * them let an older key in, and the question what Available is to mean, for
 * whoever may answer it. Nothing where nothing of that holds. onAnswered puts the
 * focus somewhere as the question goes away.
 */
export function AccountRescueInfo({ account, canWrite, onAnswered }: { account: Account; canWrite: boolean; onAnswered: () => void }) {
  const multi = useMultiNamespace();
  const [ns] = useNamespace();
  const [notReady] = useNotReady(ns, [account]);
  const { required, counts, problem, newProblem, openToOldKey } = rescueOf(account);
  const states = RESCUE_STATES.filter((s) => counts[s] > 0);
  const moves = required || counts.Moving > 0 ? movesText(account) : '';
  const news = takesNewServers(account) ? newServersText(account) : '';
  const asks = canWrite && asksAboutRescue(account);
  if (!required && states.length === 0 && openToOldKey.length === 0 && !asks) return null;
  return (
    <div className="mx-4 mt-3 space-y-2 text-xs" data-testid="account-rescue">
      {states.length > 0 && (
        <p className="flex flex-wrap items-center gap-x-3 gap-y-1">
          <span className="text-muted">In the rescue system</span>
          {states.map((s) => (
            <Link
              key={s}
              to={rescueQuery(s, { namespace: multi ? account.namespace : '', account: account.name })}
              className="inline-flex items-center gap-1.5 text-accent-text whitespace-nowrap tabular hover:underline"
              aria-label={`${countText(s, counts[s])}: the hosts of ${account.name}`}
              data-testid={`rescue-count-${s}`}
            >
              <span aria-hidden className={cn('size-2 rounded-full', TONE_DOT[RESCUE_TONE[s]])} />
              {countText(s, counts[s])}
            </Link>
          ))}
        </p>
      )}
      {notReady && (
        <p className="flex flex-wrap items-baseline gap-x-3 gap-y-1" data-testid="account-not-ready">
          <span>
            {plural(notReady.n, 'host is', 'hosts are')} Pending, as {notReady.n === 1 ? 'its server does' : 'their servers do'} not wait there.
          </span>
          <MakeReadyLink account={account} n={notReady.n} />
        </p>
      )}
      {required && problem && (
        <p
          role="alert"
          className="flex items-start gap-1.5 rounded-md bg-amber-50 px-2 py-1.5 text-amber-900 dark:bg-amber-500/10 dark:text-amber-200"
          data-testid="rescue-problem"
        >
          <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0 break-words">
            {problem.charAt(0).toUpperCase() + problem.slice(1)}.
          </span>
        </p>
      )}
      {moves && (
        <p className="text-muted" data-testid="rescue-moves">
          {moves}
        </p>
      )}
      {news && (
        <p
          className={newProblem ? 'rounded-md bg-amber-50 px-2 py-1.5 break-words text-amber-900 dark:bg-amber-500/10 dark:text-amber-200' : 'break-words text-muted'}
          data-testid="new-servers-since"
        >
          {news}
        </p>
      )}
      {openToOldKey.length > 0 && (
        <p
          className="flex items-start gap-1.5 rounded-md bg-amber-50 px-2 py-1.5 text-amber-900 dark:bg-amber-500/10 dark:text-amber-200"
          data-testid="open-to-old-key"
        >
          <KeyRound className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0 wrap-anywhere">
            {openToOldKey.length === 1 ? 'This server may still let' : 'These servers may still let'} the account&apos;s old key in as root,
            until {openToOldKey.length === 1 ? 'it restarts' : 'they restart'}: {openToOldKey.slice(0, 8).join(', ')}
            {openToOldKey.length > 8 && ` and ${openToOldKey.length - 8} more`}. {seesRestart(account)}
          </span>
        </p>
      )}
      {asks && (
        <div role="group" aria-label="What Available means" className="space-y-2 rounded-lg border border-accent/30 bg-accent-soft/50 px-3 py-2" data-testid="rescue-question">
          <p>In this account Available {RESCUE_QUESTION}</p>
          <RescueAnswers account={account} onAnswered={onAnswered} />
        </div>
      )}
    </div>
  );
}
