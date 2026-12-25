// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { LifeBuoy } from 'lucide-react';
import { useState } from 'react';
import { Link } from 'react-router';
import { errorMessage } from '../../api/client';
import { useAccounts, useHostAction } from '../../api/queries';
import type { HostDetail } from '../../api/types';
import { Button, type ButtonVariant } from '../../components/ui/Button';
import { useToast } from '../../components/ui/toast-context';
import { hostTitle } from '../../lib/host';
import { busyProblem } from '../../lib/power';
import { newHostKeyPath, newHostKeyProblem, rescueProblem } from '../../lib/rescue';
import { stillInRescue } from '../../lib/waiting';
import { ActionConfirm } from './HostActions';

/**
 * The way from any server to one that waits in the rescue system: the button
 * and its dialog, for a principal with hosts.operate and hosts.update in the
 * host's namespace. What is in the way stands beside it, and leads to the
 * account's settings where they are what is (canWriteAccount).
 */
export function MakeReady({
  host,
  canWriteAccount,
  variant = 'secondary',
}: {
  host: HostDetail;
  canWriteAccount: boolean;
  variant?: ButtonVariant;
}) {
  const toast = useToast();
  const mutation = useHostAction();
  const [asking, setAsking] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const accounts = useAccounts(host.namespace);
  const account = accounts.data?.items.find((a) => a.namespace === host.namespace && a.name === host.account);
  const busy = busyProblem(host);
  const again = stillInRescue(host);
  const problem = rescueProblem(host, account, canWriteAccount);
  const inSettings = canWriteAccount && account !== undefined && problem !== null && problem === newHostKeyProblem(account, canWriteAccount);
  return (
    <>
      <Button
        size="sm"
        variant={variant}
        icon={<LifeBuoy className="size-3.5" />}
        disabled={busy !== undefined || problem !== null || mutation.isPending}
        title={busy ?? problem ?? `${again ? 'Starts the server into a fresh rescue system' : 'Has the server shut down, starts it into the rescue system'}, checks its hardware and disks there, and leaves it there.`}
        onClick={() => {
          setError(null);
          setAsking(true);
        }}
      >
        {again ? 'Make ready again…' : 'Make ready for an install…'}
      </Button>
      {!busy && problem && (
        <p className="order-last basis-full text-xs break-words text-muted" data-testid="make-ready-off">
          Cannot wait in the rescue system now: {problem}.{' '}
          {inSettings && (
            <Link to={newHostKeyPath(host)} className="text-accent-text hover:underline">
              Open the account&apos;s settings
            </Link>
          )}
        </p>
      )}
      {asking && (
        <ActionConfirm
          action="acquire-rescue"
          makeReady
          host={host}
          busy={mutation.isPending}
          error={error}
          canForce={false}
          onClose={() => setAsking(false)}
          onConfirm={(_, params) => {
            setError(null);
            mutation.mutate(
              { host, action: 'acquire-rescue', confirm: host.name, params: { ...params } },
              {
                onSuccess: () => {
                  toast.success(params.then === 'wait' ? 'Move requested' : 'Acquisition requested', `${hostTitle(host)}: the operation runs in the background.`);
                  setAsking(false);
                },
                onError: (err) => setError(`It was refused: ${errorMessage(err)}`),
              },
            );
          }}
        />
      )}
    </>
  );
}
