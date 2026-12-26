// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { FastForward, Hand } from 'lucide-react';
import { useState } from 'react';
import { errorMessage } from '../../api/client';
import { useHostAction } from '../../api/queries';
import type { Account, HostDetail } from '../../api/types';
import { Button } from '../../components/ui/Button';
import { useToast } from '../../components/ui/toast-context';
import { dayAndTime } from '../../lib/decision';
import { formatDateTime } from '../../lib/format';
import { hostTitle } from '../../lib/host';
import { rescueProblem } from '../../lib/rescue';
import { returnText, returnWaits } from '../../lib/returns';
import { ACTION_HELP } from '../../lib/status';
import { moveWaitsFor } from '../../lib/waiting';
import { HoldDialog } from './HoldPanels';

/** What the panel Rescue system says of a server that restarted while it waited, and that meshi moves back by itself. */
export function MovesBackSaid({ host, canCancel }: { host: HostDetail; canCancel: boolean }) {
  // The time at which meshi saw it: since is when the move runs, once it does.
  const since = host.lastOperation?.requestedAt ?? host.rescue?.since ?? null;
  const waits = returnWaits(host);
  const waitsFor = moveWaitsFor(host);
  return (
    <>
      <p data-testid="rescue-said">
        It restarted
        {since && (
          <>
            {' '}
            around{' '}
            <time dateTime={since} title={formatDateTime(since)} className="whitespace-nowrap">
              {dayAndTime(since)}
            </time>
          </>
        )}
        , and its old system {waits ? 'runs' : 'ran'} again. {returnText(host)}.
      </p>
      <p className="text-muted" data-testid="rescue-returns">
        {waitsFor && `It waits for its turn: ${waitsFor}. `}
        meshi asks the old system to shut down, and resets it only where somebody decided that everything on its disks may go. If it does
        not shut down, it runs on, and you decide.
        {waits && canCancel && ' Cancel… in the line of the last operation has it run on, too.'}
      </p>
    </>
  );
}

/**
 * What a person does with such a server while its move waits: move it before
 * the others, or have meshi leave it alone. Both need hosts.operate and
 * hosts.update in the host's namespace.
 */
export function MovesBackButtons({ host, account, canWriteAccount }: { host: HostDetail; account: Account | undefined; canWriteAccount: boolean }) {
  const toast = useToast();
  const mutation = useHostAction();
  const problem = rescueProblem(host, account, canWriteAccount);
  return (
    <>
      <Button
        size="sm"
        icon={<FastForward className="size-3.5" />}
        disabled={problem !== null || mutation.isPending}
        loading={mutation.isPending}
        title={problem ?? 'Moves that somebody asks for go before those of meshi. The count of the day begins anew once it is there.'}
        onClick={() =>
          mutation.mutate(
            { host, action: 'acquire-rescue', confirm: host.name, params: { then: 'wait' } },
            {
              onSuccess: () => toast.success('Move requested', `${hostTitle(host)}: the operation runs in the background.`),
              onError: (err) => toast.error('The move was refused', errorMessage(err)),
            },
          )
        }
      >
        Move it now
      </Button>
      <LeaveAlone host={host} />
    </>
  );
}

/** Has meshi leave the server alone, and not move it back: also before it has said whether it does. */
export function LeaveAlone({ host }: { host: HostDetail }) {
  const [holding, setHolding] = useState(false);
  return (
    <>
      <Button size="sm" icon={<Hand className="size-3.5" />} title={ACTION_HELP.hold} onClick={() => setHolding(true)}>
        Leave alone…
      </Button>
      {holding && <HoldDialog host={host} onClose={() => setHolding(false)} />}
    </>
  );
}
