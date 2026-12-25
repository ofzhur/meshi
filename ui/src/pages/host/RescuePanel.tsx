// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { HardDriveDownload, Power, ScanSearch } from 'lucide-react';
import { useState } from 'react';
import { errorMessage } from '../../api/client';
import { useAccounts, useHostAction } from '../../api/queries';
import type { Account, HostDetail, HostRescue, RescueState } from '../../api/types';
import { RelativeTime } from '../../components/RelativeTime';
import { Badge } from '../../components/ui/Badge';
import { Button } from '../../components/ui/Button';
import { Panel } from '../../components/ui/misc';
import { useToast } from '../../components/ui/toast-context';
import { dayAndTime } from '../../lib/decision';
import { formatDateTime } from '../../lib/format';
import { holderText } from '../../lib/hold';
import { hostTitle } from '../../lib/host';
import { installProblem } from '../../lib/install';
import { BUSY, powerProblem } from '../../lib/power';
import { isOperationActive, stepsActive } from '../../lib/status';
import { mayBeInRescue, RESCUE_LABEL, RESCUE_TONE, waitsInRescue } from '../../lib/waiting';
import { ActionConfirm } from './HostActions';
import { InstallDialog } from './InstallDialog';

/**
 * A server that somebody left in the ISP's rescue system: whether it still
 * waits there, since when, and what can be done with it. Install OS… takes
 * canInstall, Start from its disks… the rights of a reset (canForce on a
 * claimed host), and both canOperate, as Check again does.
 */
export function RescuePanel({
  host,
  canOperate,
  canForce,
  canInstall,
  canWriteAccount,
}: {
  host: HostDetail;
  canOperate: boolean;
  canForce: boolean;
  canInstall: boolean;
  canWriteAccount: boolean;
}) {
  const accounts = useAccounts(host.namespace);
  const account = accounts.data?.items.find((a) => a.namespace === host.namespace && a.name === host.account);
  const { rescue } = host;
  if (!rescue) return null;
  const state = rescue.state as RescueState;
  const mayOperate = canOperate && host.phase !== 'Archived';
  return (
    <Panel
      title="Rescue system"
      data-testid="rescue-panel"
      actions={
        <Badge tone={RESCUE_TONE[state] ?? 'neutral'} dot data-testid="rescue-state" data-state={state}>
          {RESCUE_LABEL[state] ?? state}
        </Badge>
      }
    >
      <div className="space-y-3 text-sm">
        <Said host={host} rescue={rescue} unwatched={unwatched(host, account)} canCheck={mayOperate && host.inspectionConfigured} />
        {mayOperate && (
          <Buttons host={host} account={account} canForce={canForce} canInstall={canInstall} canWriteAccount={canWriteAccount} />
        )}
      </div>
    </Panel>
  );
}

/** Whether an operation of several steps restarts the server: what holds then, that says as it ends. */
function moves(host: HostDetail): boolean {
  return !waitsInRescue(host) && stepsActive(host.lastOperation);
}

/** What Check again looks for on a server that does not wait. */
function whatCheckLooksFor(host: HostDetail): string {
  if (mayBeInRescue(host)) return ' Check again looks there once more.';
  return host.rescue?.runs === 'Leaving' ? ' Check again looks whether it left the rescue system.' : ' Check again looks whether the server is there after all.';
}

/** Why meshi does not look at the server by itself, though it waits; "" where it does. */
function unwatched(host: HostDetail, account: Account | undefined): string {
  if (host.phase === 'Archived') return 'meshi does not look at the server of an archived host';
  if (host.phase === 'Missing') return 'meshi does not look at it while its account does not list it';
  return account?.paused ? 'meshi does not look at it while its account is paused' : '';
}

/** What meshi knows of the server there, in a few sentences. */
function Said({
  host,
  rescue,
  unwatched,
  canCheck,
}: {
  host: HostDetail;
  rescue: HostRescue;
  unwatched: string;
  canCheck: boolean;
}) {
  const { state, message, since, readyAt, by } = rescue;
  const waits = waitsInRescue(host);
  return (
    <>
      {state === 'Ready' ? (
        <>
          <p data-testid="rescue-said">
            Ready for an install since <Since time={since} />
            {by && `, asked for by ${holderText(by)}`}.
          </p>
          <p className="text-muted">
            The server runs the ISP&apos;s rescue system, from memory, and not its own system. An install starts from there, without a
            restart before it. Whoever has the account&apos;s key gets in as root; password logins are off. After a restart it starts
            from its disks.
          </p>
        </>
      ) : (
        <p data-testid="rescue-said">
          <span className="break-words">{message || state}</span> <span className="text-muted">(since <Since time={since} />)</span>
        </p>
      )}
      {waits && host.disks?.word !== 'blank' && (
        <p data-testid="rescue-clean" data-clean={rescue.clean ?? 'unknown'}>
          {rescue.clean === null
            ? 'meshi does not know whether its old system shut down or was cut off.'
            : rescue.clean
              ? 'Its old system was shut down cleanly: the server was off before meshi started it there.'
              : 'Its old system was cut off while it ran. What it had not written yet is lost.'}
        </p>
      )}
      {!moves(host) && (
        <p className="text-muted" data-testid="rescue-checked">
          {unwatched
            ? `${unwatched}.`
            : waits
              ? 'meshi checks every 10 minutes.'
              : `meshi does not look by itself any more.${canCheck ? whatCheckLooksFor(host) : ''}`}
          {waits && readyAt && (
            <>
              {' '}
              The last login there that it noted was <RelativeTime time={readyAt} />.
            </>
          )}
        </p>
      )}
    </>
  );
}

/** The time since when a state holds, as decisions show theirs: "23 Dec 14:02". */
function Since({ time }: { time: string | null }) {
  if (!time) return <>an unknown time</>;
  return (
    <time dateTime={time} title={formatDateTime(time)} className="whitespace-nowrap">
      {dayAndTime(time)}
    </time>
  );
}

/** What a person does with a server in the rescue system, or one that may be there. */
function Buttons({
  host,
  account,
  canForce,
  canInstall,
  canWriteAccount,
}: {
  host: HostDetail;
  account: Account | undefined;
  canForce: boolean;
  canInstall: boolean;
  canWriteAccount: boolean;
}) {
  const toast = useToast();
  const mutation = useHostAction();
  const [dialog, setDialog] = useState<'install' | 'disks' | null>(null);
  const [error, setError] = useState<string | null>(null);
  const waits = waitsInRescue(host);
  const installReason = installProblem(host, account, canWriteAccount);
  const powerReason = powerProblem(host, canForce);
  const busy = isOperationActive(host.lastOperation?.state);
  const pending = mutation.isPending ? mutation.variables.action : undefined;
  const requested = (what: string) => toast.success(`${what} requested`, `${hostTitle(host)}: the operation runs in the background.`);
  const close = () => setDialog(null);
  return (
    <div>
      <div className="flex flex-wrap items-center gap-2" role="group" aria-label="Rescue system actions">
        {canInstall && waits && (
          <Button
            size="sm"
            icon={<HardDriveDownload className="size-3.5" />}
            disabled={installReason !== null || mutation.isPending}
            title={installReason ?? undefined}
            onClick={() => setDialog('install')}
          >
            Install OS…
          </Button>
        )}
        {host.inspectionConfigured && (
          <Button
            size="sm"
            icon={<ScanSearch className="size-3.5" />}
            disabled={busy || mutation.isPending}
            loading={pending === 'inspect'}
            title={busy ? BUSY : waits ? CHECK_HELP.waits : CHECK_HELP.left}
            onClick={() =>
              mutation.mutate(
                { host, action: 'inspect' },
                {
                  onSuccess: () => requested('Check'),
                  onError: (err) => toast.error('Check again was refused', errorMessage(err)),
                },
              )
            }
          >
            Check again
          </Button>
        )}
        {mayBeInRescue(host) && !moves(host) && (
          <Button
            size="sm"
            icon={<Power className="size-3.5" />}
            disabled={powerReason !== undefined || mutation.isPending}
            title={powerReason ?? 'Resets the server: its old system starts again.'}
            onClick={() => {
              setError(null);
              setDialog('disks');
            }}
          >
            Start from its disks…
          </Button>
        )}
      </div>
      {canInstall && waits && installReason && !busy && (
        <p className="mt-2 text-xs break-words text-muted" data-testid="rescue-install-off">
          No install now: {installReason}.
        </p>
      )}
      {dialog === 'install' && <InstallDialog host={host} onClose={close} />}
      {dialog === 'disks' && (
        <ActionConfirm
          action="reset"
          fromDisks
          host={host}
          busy={mutation.isPending}
          error={error}
          canForce={canForce}
          onClose={close}
          onConfirm={(force) => {
            setError(null);
            mutation.mutate(
              { host, action: 'reset', force },
              {
                onSuccess: () => {
                  requested('Start from its disks');
                  close();
                },
                onError: (err) => setError(`Start from its disks was refused: ${errorMessage(err)}`),
              },
            );
          }}
        />
      )}
    </div>
  );
}

const CHECK_HELP = {
  waits: 'Logs in to the rescue system there, and reads the hardware and what is on the disks, with commands that only read.',
  left: 'Looks whether the server is in the rescue system after all. If not, meshi logs in to the system that runs, as Inspect does.',
} as const;
