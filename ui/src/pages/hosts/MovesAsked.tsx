// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useQueryClient } from '@tanstack/react-query';
import { useEffect, useRef, useState } from 'react';
import { errorMessage } from '../../api/client';
import { invalidateAccounts, invalidateHosts, forgetRequestedOperation, recordOperation } from '../../api/queries';
import type { Host } from '../../api/types';
import { useApi, useAuth } from '../../auth/auth-context';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { plural } from '../../lib/format';
import { hostTitle, showsObjectName } from '../../lib/host';
import { askForMoves, moveWaits, outcomeNow, type Move, type MoveOutcome } from '../../lib/makeReady';
import { newServerComes } from '../../lib/newServers';
import { returnUndecided, returnWaits } from '../../lib/returns';
import { stepText } from '../../lib/status';
import { cn, objectKey, settleAll } from '../../lib/util';
import { placeInLine } from '../../lib/waiting';

/**
 * Asks for the moves that a person confirmed, each once, and says for each server
 * what happened, and where it is now: whoever sees that some were refused, or
 * stopped half way, asks again for the rest (onAgain), with the dialog that asks
 * before it. It withdraws the moves that still wait for their turn, too.
 */
export function MovesAsked({ moves, now, onClose, onAgain }: { moves: Move[]; now: Host[]; onClose: () => void; onAgain: (rest: Host[]) => void }) {
  const api = useApi();
  const me = useAuth().session?.principal.name ?? '';
  const qc = useQueryClient();
  const [outcomes, setOutcomes] = useState<Record<string, MoveOutcome>>({});
  const [asking, setAsking] = useState(true);
  const [withdrawing, setWithdrawing] = useState(false);
  const [stopping, setStopping] = useState(false);
  const stopped = useRef(false);
  const begun = useRef(false);
  const statusRef = useRef<HTMLParagraphElement>(null);

  const note = (host: Host, outcome: MoveOutcome) => setOutcomes((o) => ({ ...o, [objectKey(host)]: outcome }));
  const readAgain = () => {
    void invalidateHosts(qc);
    void invalidateAccounts(qc);
    void qc.invalidateQueries({ queryKey: ['disk-plan'] });
    void qc.invalidateQueries({ queryKey: ['host-disks'] });
  };

  useEffect(() => {
    stopped.current = false;
    // Once for each time that somebody confirmed, however often this runs.
    if (!begun.current) {
      begun.current = true;
      void askForMoves(api, moves, {
        stopped: () => stopped.current,
        onOutcome: (host, outcome) => {
          note(host, outcome);
          if (outcome.state === 'asked') recordOperation(qc, host, outcome.operation);
        },
      }).finally(() => {
        setAsking(false);
        readAgain();
      });
    }
    // Nobody sees any more what happens to the others: they stay as they are.
    return () => {
      stopped.current = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- it asks for what was confirmed, once
  }, []);

  // The browser asks before the page goes: the servers that are not asked for yet stay behind.
  useEffect(() => {
    if (!asking) return;
    const warn = (e: BeforeUnloadEvent) => e.preventDefault();
    window.addEventListener('beforeunload', warn);
    return () => window.removeEventListener('beforeunload', warn);
  }, [asking]);

  const hostNow = (m: Move) => now.find((h) => objectKey(h) === objectKey(m.host)) ?? m.host;
  const of = (m: Move): MoveOutcome => outcomeNow(outcomes[objectKey(m.host)] ?? { state: 'waits' }, m.host, hostNow(m), me);
  const count = (...states: MoveOutcome['state'][]) => moves.filter((m) => states.includes(of(m).state)).length;
  const waiting = moves.filter((m) => {
    const outcome = of(m);
    const host = hostNow(m);
    return outcome.state === 'asked' && moveWaits(host) && host.lastOperation?.id === outcome.operation.id;
  });
  const rest = moves.filter((m) => ['refused', 'notAsked'].includes(of(m).state));

  // The button that had the focus may be gone or off now: whoever has only the
  // keyboard goes on from what it says, at the head of the list.
  useEffect(() => {
    if (document.activeElement === document.body) statusRef.current?.focus();
  }, [asking, withdrawing, waiting.length]);

  const withdraw = async () => {
    setWithdrawing(true);
    await settleAll(waiting, async (m) => {
      const outcome = of(m);
      if (outcome.state !== 'asked') return;
      try {
        await api.withdrawOperation(m.host.namespace, m.host.name, outcome.operation.id);
        forgetRequestedOperation(qc, m.host);
        note(m.host, { state: 'withdrawn' });
      } catch (err) {
        note(m.host, { ...outcome, note: `It could not be withdrawn: ${errorMessage(err)}` });
      }
    });
    setWithdrawing(false);
    readAgain();
  };

  const unsure = moves.filter((m) => {
    const outcome = of(m);
    return outcome.state === 'refused' && outcome.unsure !== '';
  }).length;
  const done = [
    `${count('asked', 'withdrawn')} of ${plural(moves.length, 'server')} asked for`,
    count('refused') > unsure ? `${count('refused') - unsure} refused` : '',
    unsure > 0 ? `${unsure} without a good answer` : '',
    count('notAsked') > 0 ? `${count('notAsked')} not asked for` : '',
    count('withdrawn') > 0 ? `${count('withdrawn')} withdrawn` : '',
  ].filter(Boolean);
  return (
    <Dialog
      open
      size="lg"
      busy={asking || withdrawing}
      onClose={onClose}
      title={asking ? `Asking for ${plural(moves.length, 'server')}…` : 'What was asked for'}
      footer={
        asking ? (
          // (the key: else React makes this button, with its focus, the first of those below)
          <Button
            key="stop"
            data-autofocus
            disabled={stopping}
            onClick={() => {
              stopped.current = true;
              setStopping(true);
            }}
          >
            Stop here
          </Button>
        ) : (
          <>
            {waiting.length > 0 && (
              <Button loading={withdrawing} onClick={() => void withdraw()}>
                Withdraw the {waiting.length === 1 ? 'one that waits' : `${waiting.length} that wait`}
              </Button>
            )}
            {rest.length > 0 && (
              <Button disabled={withdrawing} onClick={() => onAgain(rest.map(hostNow))}>
                Ask again for {rest.length === 1 ? 'the one that is left' : `the ${rest.length} that are left`}…
              </Button>
            )}
            <Button variant="primary" disabled={withdrawing} onClick={onClose}>
              Close
            </Button>
          </>
        )
      }
    >
      <div className="space-y-3 text-sm">
        <p ref={statusRef} tabIndex={-1} role="status" className="font-medium focus:outline-none" data-testid="moves-asked">
          {done.join(', ')}.
        </p>
        <p className="text-xs text-muted">
          {asking
            ? 'Leave this page open until it is through. What was asked for goes on without it; the servers that are left stay as they are then, and you can select them again.'
            : `What was asked for goes on when you close this. The hosts say where their servers are.${waiting.length > 0 ? ' A move that is withdrawn leaves its server as it is, and what was decided about its disks as well.' : ''}`}
        </p>
        <ul
          tabIndex={0}
          aria-label="What happened to each server"
          className="divide-y divide-border rounded-md border border-border"
          data-testid="moves-list"
        >
          {moves.map((m) => {
            const outcome = of(m);
            const said = whatHappened(outcome, hostNow(m), m.host);
            return (
              <li key={objectKey(m.host)} className="px-3 py-2 wrap-anywhere" data-testid="moves-server" data-state={outcome.state}>
                <span className="font-medium">{hostTitle(m.host)}</span>
                {showsObjectName(m.host) && <span className="text-xs text-muted"> {m.host.name}</span>}
                <p className={cn('text-xs', said.bad ? 'text-rose-700 dark:text-rose-300' : 'text-muted')}>{said.text}</p>
              </li>
            );
          })}
        </ul>
      </div>
    </Dialog>
  );
}

/** What happened to a server's request, and where that is now, as the host says it; before is the host as somebody asked. */
function whatHappened(outcome: MoveOutcome, host: Host, before: Host): { text: string; bad?: boolean } {
  switch (outcome.state) {
    case 'waits':
      return { text: 'Not asked for yet.' };
    case 'asking':
      return { text: 'Asking…' };
    case 'notAsked':
      return { text: 'Not asked for: it stays as it is.' };
    case 'withdrawn':
      return {
        text: `Asked for and withdrawn: it stays as it is.${
          returnWaits(before) || returnUndecided(before) ? ' meshi does not move it back by itself any more.' : newServerComes(before) ? ' meshi does not move it there by itself any more.' : ''
        }`,
      };
    case 'refused':
      return { text: outcome.why, bad: true };
  }
  const note = outcome.note ? ` ${outcome.note}.` : '';
  const op = host.lastOperation;
  if (op?.id !== outcome.operation.id) return { text: `Asked for.${note}` };
  switch (op.state) {
    case 'Pending': {
      const place = placeInLine(host);
      return { text: `Asked for: it waits for its turn${place && `, ${place}`}.${note}` };
    }
    case 'Running':
      return { text: `On its way${op.step ? `, ${stepText(op)}` : ''}.${note}` };
    case 'Failed':
      return { text: `It did not go through: ${op.message}`, bad: true };
  }
  return { text: `It went through: ${op.message || 'the server waits in the rescue system'}` };
}
