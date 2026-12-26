// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useRef } from 'react';
import { Link } from 'react-router';
import { errorMessage } from '../api/client';
import { useLeaveAsItIs } from '../api/queries';
import type { Account } from '../api/types';
import { requiresRescue, rescueSettingPath } from '../lib/rescueSetting';
import { Button } from './ui/Button';
import { useToast } from './ui/toast-context';

/** What Available says of a host whose account does not have its servers wait in the rescue system. */
export const RESCUE_QUESTION = 'does not mean that a server is ready for an install: it may run its own system, or be off.';

/**
 * The two answers to what Available is to mean in an account: its settings
 * open at the box, where nothing changes before somebody saves, or everything
 * stays, and nobody is asked again. The question goes away with an answer:
 * onAnswered puts the focus somewhere else, where it was here.
 */
export function RescueAnswers({ account, onAnswered }: { account: Account; onAnswered: () => void }) {
  const toast = useToast();
  const leave = useLeaveAsItIs();
  const boxRef = useRef<HTMLDivElement>(null);
  const answered = () => {
    const { activeElement: at } = document;
    // The button is off while it asks, and some browsers take the focus from it then.
    if (!at || at === document.body || boxRef.current?.contains(at)) onAnswered();
  };
  return (
    <div ref={boxRef} className="flex flex-wrap items-center gap-x-3 gap-y-2">
      <Link to={rescueSettingPath(account)} className="text-xs font-medium text-accent-text hover:underline">
        Have them wait in the rescue system…
      </Link>
      <Button
        size="sm"
        loading={leave.isPending}
        data-leaves={`${account.namespace}/${account.name}`}
        title="Changes nothing, and is not asked again. The account's settings have it later, too."
        onClick={() =>
          leave.mutate(account, {
            onSuccess: (now) => {
              if (requiresRescue(now)) toast.info('Somebody has answered already', `The servers of ${account.name} are to wait in the rescue system.`);
              else toast.success('Left as it is', account.name);
              answered();
            },
            onError: (err) => toast.error('Could not change the account', errorMessage(err)),
          })
        }
      >
        Leave it as it is
      </Button>
    </div>
  );
}
