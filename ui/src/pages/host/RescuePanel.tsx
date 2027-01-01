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
import { isGivenBack } from '../../lib/giveBack';
import { holderText } from '../../lib/hold';
import { hostTitle } from '../../lib/host';
import { installProblem } from '../../lib/install';
import { movesNewServer, newServerComes } from '../../lib/newServers';
import { busyProblem, isClaimed, powerProblem } from '../../lib/power';
import { mayLetOldKeyIn, readyForOldKey } from '../../lib/rescueSetting';
import { afterRestart, movesBack, returnDecided, returnUndecided, returnWaits } from '../../lib/returns';
import { stepsActive } from '../../lib/status';
import {
  cannotKeepThere,
  keepsDataText,
  lacksKey,
  mayBeInRescue,
  moveWaitsFor,
  movesToRescue,
  neverThere,
  placeInLine,
  RESCUE_LABEL,
  RESCUE_TONE,
  rescueRequired,
  waitsInRescue,
} from '../../lib/waiting';
import { ActionConfirm } from './HostActions';
import { InstallDialog } from './InstallDialog';
import { MakeReady } from './MakeReady';
import { LeaveAlone, MovesBackButtons, MovesBackSaid } from './MovesBack';
import { NewServerSaid } from './NewServerSaid';

/**
 * A server that somebody left in the ISP's rescue system, or that its account
 * wants there: whether it waits there, or moves there, since when, and what can
 * be done with it. Install OS… takes canInstall, Start from its disks… the
 * rights of a reset (canForce on a claimed host), Make ready for an install…
 * canUpdate, and each of them canOperate, as Check again does. A claimed host
 * is neither installed, left alone nor moved there, and has a move withdrawn
 * only with canForce.
 */
export function RescuePanel({
  host,
  canOperate,
  canUpdate,
  canForce,
  canInstall,
  canWriteAccount,
}: {
  host: HostDetail;
  canOperate: boolean;
  canUpdate: boolean;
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
  const mayCancel = mayOperate && canUpdate && (canForce || !isClaimed(host));
  const oldKey = readyForOldKey(host, account);
  return (
    <Panel
      title="Rescue system"
      data-testid="rescue-panel"
      actions={
        <Badge tone={oldKey ? 'warning' : (RESCUE_TONE[state] ?? 'neutral')} dot data-testid="rescue-state" data-state={state}>
          {oldKey ? 'lets the old key in' : (RESCUE_LABEL[state] ?? state)}
        </Badge>
      }
    >
      <div className="space-y-3 text-sm">
        {movesBack(host) ? (
          <MovesBackSaid host={host} canCancel={mayCancel} />
        ) : movesNewServer(host) || newServerComes(host) ? (
          <NewServerSaid host={host} canCancel={mayCancel} />
        ) : (
          <Said
            host={host}
            rescue={rescue}
            afterRestart={afterRestart(host, account)}
            unwatched={unwatched(host, account)}
            oldKey={oldKey ? keySince(account) : ''}
            mayLetOldKeyIn={mayLetOldKeyIn(host, account)}
            canCheck={mayOperate && host.inspectionConfigured}
            canCancel={mayCancel}
          />
        )}
        {mayOperate && (
          <Buttons
            host={host}
            account={account}
            oldKey={oldKey}
            canUpdate={canUpdate}
            canForce={canForce}
            canInstall={canInstall}
            canWriteAccount={canWriteAccount}
          />
        )}
      </div>
    </Panel>
  );
}

/** Whether an operation of several steps restarts the server, or one that moves it waits: what holds then, that says as it ends. */
function moves(host: HostDetail): boolean {
  return movesToRescue(host) || (!waitsInRescue(host) && stepsActive(host.lastOperation));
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

const NOT_LEFT_YET = "It may still let the account's old key in: meshi looks every 10 minutes whether another system runs, without a login.";

const KEY_AGAIN = 'meshi looks every 10 minutes, and logs in there once the account has the key again that this rescue system lets in.';

/** Whether meshi goes on looking at a server that is not ready there, and for what. */
function looksOn(host: HostDetail, mayLetOldKeyIn: boolean): string {
  if (returnUndecided(host)) return 'meshi looks at it within a minute or two, and moves it back where it may.';
  if (mayLetOldKeyIn) return NOT_LEFT_YET;
  if (returnDecided(host)) return 'meshi does not look at it again by itself, and does not move it back later either: you decide.';
  return lacksKey(host) ? KEY_AGAIN : 'meshi does not look by itself any more.';
}

/** Whom a rescue system lets in that a server was moved to before its account's key changed. */
function keySince(account: Account | undefined): string {
  return account?.inspection?.sshKeySecret
    ? 'The account has another key since. This rescue system lets the old one in as root, and not the new one, until the server restarts.'
    : 'The account has no key any more. This rescue system lets the one that it had in as root, until the server restarts.';
}

/** What meshi knows of the server there, in a few sentences. */
function Said({
  host,
  rescue,
  afterRestart,
  unwatched,
  oldKey,
  mayLetOldKeyIn,
  canCheck,
  canCancel,
}: {
  host: HostDetail;
  rescue: HostRescue;
  afterRestart: string;
  unwatched: string;
  /** What to say of one that is ready and lets only an older key in; "" for every other. */
  oldKey: string;
  /** It may let an older key in, ready or not: meshi looks at it until it has seen another system there. */
  mayLetOldKeyIn: boolean;
  canCheck: boolean;
  /** It may withdraw a move that waits. */
  canCancel: boolean;
}) {
  const { state, message, since, readyAt, by } = rescue;
  const waits = waitsInRescue(host);
  const inLine = placeInLine(host);
  const waitsFor = moveWaitsFor(host);
  const keeps = keepsDataText(host);
  const cannotKeep = cannotKeepThere(host);
  return (
    <>
      {state === 'Ready' ? (
        <>
          <p data-testid="rescue-said">
            {oldKey || keeps ? 'In the rescue system' : 'Ready for an install'} since <Since time={since} />
            {by && `, asked for by ${holderText(by)}`}.
          </p>
          <p className="text-muted" data-testid="rescue-panel-words">
            The server runs the ISP&apos;s rescue system, from memory, and not its own system.{' '}
            {oldKey ||
              `${keeps || 'An install starts from there, without a restart before it.'} Whoever has the account's key gets in as root; password logins are off.`}{' '}
            {afterRestart}
          </p>
        </>
      ) : (
        <p data-testid="rescue-said">
          <span className="break-words">{message || state}</span>
          {since && (
            <>
              {' '}
              <span className="text-muted">
                (since <Since time={since} />
                {state === 'Moving' && by && `, asked for by ${holderText(by)}`})
              </span>
            </>
          )}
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
      {inLine && (
        <p data-testid="rescue-in-line">
          {state === 'Ready' && 'Another move is asked for, and waits for its turn. '}
          Of the account&apos;s moves that wait, {inLine}
          {waitsFor && `: ${waitsFor}`}.{' '}
          {canCancel && 'Cancel… in the line of the last operation withdraws the request.'}
        </p>
      )}
      {cannotKeep && state !== 'Ready' && !movesToRescue(host) && <p data-testid="rescue-keeps">{keeps}</p>}
      {!waits && !movesToRescue(host) && host.phase === 'Pending' && rescueRequired(host) && (
        <p className="text-muted" data-testid="rescue-required">
          The host is Available only while its server waits there: its account says so.{keeps && !cannotKeep && ` ${keeps}`}
        </p>
      )}
      {!moves(host) && !neverThere(host) && (
        <p className="text-muted" data-testid="rescue-checked">
          {unwatched
            ? `${unwatched}.`
            : waits
              ? 'meshi checks every 10 minutes.'
              : `${looksOn(host, mayLetOldKeyIn)}${canCheck ? whatCheckLooksFor(host) : ''}`}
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
  oldKey,
  canUpdate,
  canForce,
  canInstall,
  canWriteAccount,
}: {
  host: HostDetail;
  account: Account | undefined;
  /** It is ready, and lets only an older key in: to be made ready again. */
  oldKey: boolean;
  canUpdate: boolean;
  canForce: boolean;
  canInstall: boolean;
  canWriteAccount: boolean;
}) {
  const toast = useToast();
  const mutation = useHostAction();
  const [dialog, setDialog] = useState<'install' | 'disks' | null>(null);
  const [error, setError] = useState<string | null>(null);
  const waits = waitsInRescue(host);
  // Not where another way is the only one: without an address, or for a server that is somebody's.
  const canMakeReady =
    canUpdate &&
    (oldKey || host.rescue?.state !== 'Ready') &&
    // (a move that somebody asks for takes the place of that of a new server)
    (!moves(host) || newServerComes(host)) &&
    host.ipv4 !== '' &&
    ['Pending', 'Available', 'Maintenance'].includes(host.phase);
  const claimed = isClaimed(host);
  const offersInstall = canInstall && waits && !oldKey && !claimed;
  const installReason = installProblem(host, account, canWriteAccount);
  const powerReason = powerProblem(host, canForce);
  const busy = busyProblem(host);
  const pending = mutation.isPending ? mutation.variables.action : undefined;
  const requested = (what: string) => toast.success(`${what} requested`, `${hostTitle(host)}: the operation runs in the background.`);
  const close = () => setDialog(null);
  return (
    <div>
      <div className="flex flex-wrap items-center gap-2" role="group" aria-label="Rescue system actions">
        {offersInstall && (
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
        {host.inspectionConfigured && !neverThere(host) && !movesToRescue(host) && (
          <Button
            size="sm"
            icon={<ScanSearch className="size-3.5" />}
            disabled={busy !== undefined || mutation.isPending}
            loading={pending === 'inspect'}
            title={busy ?? (waits ? CHECK_HELP.waits : CHECK_HELP.left)}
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
        {mayBeInRescue(host) && !moves(host) && !isGivenBack(host) && (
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
        {canMakeReady && <MakeReady host={host} canWriteAccount={canWriteAccount} />}
        {canUpdate && !claimed && (returnUndecided(host) || newServerComes(host)) && <LeaveAlone host={host} />}
        {canUpdate && !claimed && movesBack(host) && returnWaits(host) && <MovesBackButtons host={host} account={account} canWriteAccount={canWriteAccount} />}
      </div>
      {offersInstall && installReason && !busy && (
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
