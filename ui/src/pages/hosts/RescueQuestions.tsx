// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useRef } from 'react';
import { Link } from 'react-router';
import { useAccounts } from '../../api/queries';
import { useAuth } from '../../auth/auth-context';
import { RESCUE_QUESTION, RescueAnswers } from '../../components/RescueQuestion';
import { plural } from '../../lib/format';
import { useMultiNamespace, withNamespace } from '../../lib/namespace';
import { asksAboutRescue } from '../../lib/rescueSetting';

/** How many accounts are asked about here; the accounts page asks about each. */
const SHOWN = 3;

/**
 * Asks once for each account of the namespace, or of all, what Available is to
 * mean there: whoever may write one reads it above the hosts that it is about.
 * After an answer the focus goes to the next question, the one before for the
 * last; onAnswered puts it somewhere when none is left.
 */
export function RescueQuestions({ namespace, onAnswered }: { namespace: string; onAnswered: () => void }) {
  const listRef = useRef<HTMLUListElement>(null);
  const { can } = useAuth();
  const multi = useMultiNamespace();
  const accounts = useAccounts(namespace).data?.items ?? [];
  const asked = accounts.filter((a) => can('accounts.write', a.namespace) && asksAboutRescue(a));
  if (asked.length === 0) return null;
  const more = asked.length - SHOWN;
  const answered = (i: number) => {
    const buttons = Array.from(listRef.current?.querySelectorAll<HTMLButtonElement>('button[data-leaves]') ?? []);
    const next = buttons[i + 1] ?? buttons[i - 1];
    if (next) next.focus();
    else onAnswered();
  };
  return (
    <section className="rounded-xl border border-accent/30 bg-accent-soft/50 px-4 py-3 text-sm" aria-label="What Available means" data-testid="rescue-questions">
      <p>
        In {asked.length === 1 ? 'this account' : 'these accounts'} Available {RESCUE_QUESTION}
      </p>
      <ul ref={listRef} className="mt-2 space-y-2">
        {asked.slice(0, SHOWN).map((a, i) => (
          <li key={`${a.namespace}/${a.name}`} className="flex flex-wrap items-center gap-x-4 gap-y-1">
            <span className="min-w-0 font-medium wrap-anywhere">
              {multi && <span className="font-normal text-muted">{a.namespace}/</span>}
              {a.name}
            </span>
            <RescueAnswers account={a} onAnswered={() => answered(i)} />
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
