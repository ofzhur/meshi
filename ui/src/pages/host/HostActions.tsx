// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { EllipsisVertical, Hand, HardDriveDownload, KeyRound, LifeBuoy, Power, PowerOff, RefreshCw, RotateCcw, ScanSearch, Zap, ZapOff } from 'lucide-react';
import { useId, useState } from 'react';
import { useNavigate } from 'react-router';
import { errorMessage } from '../../api/client';
import { useAccounts, useHostAction } from '../../api/queries';
import type { HostAction, HostDetail } from '../../api/types';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { Button } from '../../components/ui/Button';
import { Checkbox } from '../../components/ui/form';
import { Menu, MenuItem, MenuSeparator } from '../../components/ui/Menu';
import { useToast } from '../../components/ui/toast-context';
import { mayBeRuledOut } from '../../lib/acquisition';
import { heldText } from '../../lib/hold';
import { hostTitle, showsObjectName } from '../../lib/host';
import { installProblem } from '../../lib/install';
import { newHostKeyPath, newHostKeyProblem, rescueProblem } from '../../lib/rescue';
import { ACTION_HELP, ACTION_LABEL, isOperationActive } from '../../lib/status';
import { HoldDialog } from './HoldPanels';
import { InstallDialog } from './InstallDialog';

/** How an action is confirmed: not at all, with a dialog, or by typing the host's object name. */
const CONFIRM: Record<HostAction, 'none' | 'dialog' | 'type'> = {
  refresh: 'none',
  inspect: 'none',
  'power-on': 'none',
  'power-off': 'dialog',
  reboot: 'dialog',
  'power-off-hard': 'type',
  reset: 'type',
  'acquire-rescue': 'type',
  // Asked for in the Acquisition panel, not here.
  acquire: 'none',
  accept: 'none',
  // Asked for in the Server panel's reverse DNS dialog, not here.
  'set-rdns': 'none',
  // In dialogs of their own (HoldPanels.tsx); nobody types a name there.
  hold: 'none',
  release: 'none',
  // In a dialog of its own (InstallDialog.tsx), which asks for the name.
  install: 'none',
};

const POWER: HostAction[] = ['power-on', 'power-off', 'power-off-hard', 'reboot', 'reset'];

/** Who claimed a host, for the sentences about force. */
function claimedBy(host: HostDetail): string {
  return host.consumer ? `${host.consumer.kind} ${host.consumer.namespace}/${host.consumer.name}` : 'a cluster';
}

/**
 * The operations of a host, for a principal with hosts.operate in its
 * namespace. canUpdate says whether they hold hosts.update there too,
 * which leaving the server alone and an acquisition through the rescue
 * system need, and canForce hosts.force: power actions on a claimed host
 * need it. canInstall says whether they hold hosts.install: installing an
 * operating system needs it. canWriteAccount says whether they hold
 * accounts.write: where the account's SSH settings keep the rescue system
 * shut, the menu leads there.
 */
export function HostActions({
  host,
  canUpdate,
  canForce,
  canInstall = false,
  canWriteAccount = false,
}: {
  host: HostDetail;
  canUpdate: boolean;
  canForce: boolean;
  canInstall?: boolean;
  canWriteAccount?: boolean;
}) {
  const toast = useToast();
  const navigate = useNavigate();
  const mutation = useHostAction();
  const [confirm, setConfirm] = useState<HostAction | null>(null);
  const [confirmError, setConfirmError] = useState<string | null>(null);
  const [holding, setHolding] = useState(false);
  const [installing, setInstalling] = useState(false);

  const caps = host.accountCapabilities;
  const active = isOperationActive(host.lastOperation?.state);
  const canPower = caps.includes('power');
  const canDescribe = caps.length === 0 || caps.includes('describe');
  const claimed = host.phase === 'Claimed';
  const busyReason = active ? 'An operation is running on this host' : undefined;
  const forceReason =
    claimed && !canForce
      ? `Claimed by ${claimedBy(host)}: power actions need force, and force needs the permission hosts.force`
      : undefined;
  const powerReason = busyReason ?? (canPower ? forceReason : "The account's provider cannot switch power");
  const accounts = useAccounts(host.namespace);
  const account = accounts.data?.items.find((a) => a.namespace === host.namespace && a.name === host.account);
  // Leaving a server alone asks nothing of it or its provider; a claimed
  // host is the cluster's, and a held one is left alone already.
  const offersHold = canUpdate && host.hold === null;
  const holdReason = busyReason ?? (claimed ? `Claimed by ${claimedBy(host)}: what is on it is the cluster's` : undefined);
  const menuReason = powerReason && (!offersHold || holdReason) ? powerReason : undefined;
  const rescueReason = canUpdate ? rescueProblem(host, account, canWriteAccount) : null;
  const installReason = canInstall ? installProblem(host, account, canWriteAccount) : null;
  // A setting of the account is in the way of an item, and nothing before
  // it: whoever may change it gets there from the menu. An item that is off
  // cannot hold a link.
  const newHostKey = account ? newHostKeyProblem(account, canWriteAccount) : null;
  const leadsToSetting = canWriteAccount && newHostKey !== null && [rescueReason, installReason].includes(newHostKey);

  /** Runs an action; one confirmed in a dialog reports a refusal there. */
  const run = (action: HostAction, force = false, inDialog = false) => {
    setConfirmError(null);
    mutation.mutate(
      // The API checks the name that was typed for this one too.
      { host, action, force, confirm: action === 'acquire-rescue' ? host.name : undefined },
      {
        onSuccess: () => {
          toast.success(`${ACTION_LABEL[action]} requested`, `${hostTitle(host)}: the operation runs in the background.`);
          setConfirm(null);
        },
        onError: (err) => {
          if (inDialog) setConfirmError(`${ACTION_LABEL[action]} was refused: ${errorMessage(err)}`);
          else toast.error(`${ACTION_LABEL[action]} was refused`, errorMessage(err));
        },
      },
    );
  };

  const ask = (action: HostAction) => {
    setConfirmError(null);
    setConfirm(action);
  };

  const request = (action: HostAction) => {
    // A claimed host needs force for power actions, and whoever switches
    // a held one reads first who left it alone: always ask then.
    if (CONFIRM[action] === 'none' && !((claimed || host.hold) && POWER.includes(action))) run(action);
    else ask(action);
  };

  const pending = mutation.isPending ? mutation.variables?.action : undefined;

  return (
    <div className="flex flex-wrap items-center gap-2" role="group" aria-label="Host actions">
      {canDescribe && (
        <Button
          size="sm"
          icon={<RefreshCw className="size-3.5" />}
          onClick={() => request('refresh')}
          disabled={active || mutation.isPending}
          loading={pending === 'refresh'}
          title={busyReason ?? ACTION_HELP.refresh}
        >
          Refresh
        </Button>
      )}
      {host.inspectionConfigured && (
        <Button
          size="sm"
          icon={<ScanSearch className="size-3.5" />}
          onClick={() => request('inspect')}
          disabled={active || mutation.isPending}
          loading={pending === 'inspect'}
          title={busyReason ?? ACTION_HELP.inspect}
        >
          Inspect
        </Button>
      )}
      {host.power !== 'on' && (
        <Button
          size="sm"
          icon={<Power className="size-3.5" />}
          onClick={() => request('power-on')}
          disabled={Boolean(powerReason) || mutation.isPending}
          loading={pending === 'power-on'}
          title={powerReason ?? ACTION_HELP['power-on']}
        >
          Power on
        </Button>
      )}
      {host.power !== 'off' && (
        <Button
          size="sm"
          icon={<PowerOff className="size-3.5" />}
          onClick={() => request('power-off')}
          disabled={Boolean(powerReason) || mutation.isPending}
          loading={pending === 'power-off'}
          title={powerReason ?? ACTION_HELP['power-off']}
        >
          Power off
        </Button>
      )}
      <Button
        size="sm"
        icon={<RotateCcw className="size-3.5" />}
        onClick={() => request('reboot')}
        disabled={Boolean(powerReason) || mutation.isPending}
        loading={pending === 'reboot'}
        title={powerReason ?? ACTION_HELP.reboot}
      >
        Reboot
      </Button>
      <Menu
        label="More actions"
        trigger={<EllipsisVertical className="size-4" />}
        size="icon"
        align="end"
        disabled={Boolean(menuReason) || mutation.isPending}
        title={powerReason}
        data-testid="danger-menu"
      >
        {offersHold && (
          <>
            <MenuItem
              icon={<Hand className="size-3.5" />}
              disabled={Boolean(holdReason)}
              title={holdReason}
              hint={busyReason ? 'busy' : claimed ? 'claimed' : undefined}
              onSelect={() => setHolding(true)}
            >
              Leave this server alone…
            </MenuItem>
            <MenuSeparator />
          </>
        )}
        <MenuItem
          danger
          icon={<ZapOff className="size-3.5" />}
          disabled={Boolean(powerReason)}
          title={powerReason}
          onSelect={() => ask('power-off-hard')}
        >
          Power off (hard)…
        </MenuItem>
        <MenuItem danger icon={<Zap className="size-3.5" />} disabled={Boolean(powerReason)} title={powerReason} onSelect={() => ask('reset')}>
          Reset…
        </MenuItem>
        {canUpdate && (
          <MenuItem
            danger
            icon={<LifeBuoy className="size-3.5" />}
            reason={rescueReason ?? undefined}
            onSelect={() => ask('acquire-rescue')}
          >
            Acquire through rescue…
          </MenuItem>
        )}
        {canInstall && (
          <MenuItem
            danger
            icon={<HardDriveDownload className="size-3.5" />}
            reason={installReason ?? undefined}
            onSelect={() => setInstalling(true)}
          >
            Install OS…
          </MenuItem>
        )}
        {leadsToSetting && (
          <MenuItem icon={<KeyRound className="size-3.5" />} onSelect={() => void navigate(newHostKeyPath(host))}>
            Open the account&apos;s SSH settings…
          </MenuItem>
        )}
      </Menu>

      {holding && <HoldDialog host={host} onClose={() => setHolding(false)} />}
      {installing && <InstallDialog host={host} onClose={() => setInstalling(false)} />}

      {confirm && (
        <ActionConfirm
          action={confirm}
          host={host}
          busy={mutation.isPending}
          error={confirmError}
          onClose={() => setConfirm(null)}
          canForce={canForce}
          onConfirm={(force) => run(confirm, force, true)}
        />
      )}
    </div>
  );
}

/** Asks before an action: what it does to the server, and for the hardest ones the host's object name. */
export function ActionConfirm({
  action,
  host,
  busy,
  error,
  canForce,
  onClose,
  onConfirm,
}: {
  action: HostAction;
  host: HostDetail;
  busy: boolean;
  error: string | null;
  canForce: boolean;
  onClose: () => void;
  onConfirm: (force: boolean) => void;
}) {
  const id = useId();
  const [force, setForce] = useState(false);
  const claimed = canForce && host.phase === 'Claimed' && POWER.includes(action);
  const hard = CONFIRM[action] === 'type';
  return (
    <ConfirmDialog
      open
      onClose={onClose}
      onConfirm={() => onConfirm(force)}
      busy={busy}
      error={error}
      danger={action !== 'power-on'}
      title={action === 'acquire-rescue' ? `Acquire ${hostTitle(host)} through the rescue system?` : `${ACTION_LABEL[action]} ${hostTitle(host)}?`}
      confirmLabel={ACTION_LABEL[action]}
      typeToConfirm={hard ? host.name : undefined}
      typeToConfirmWhat="the host's object name"
    >
      {host.hold && (
        <p className="font-medium break-words" data-testid="held-sentence">
          {heldText(host)}.{host.hold.note && <span className="font-normal"> “{host.hold.note}”</span>}
        </p>
      )}
      <p>{ACTION_HELP[action]}</p>
      {action === 'acquire-rescue' && <RescueSteps host={host} />}
      <p className="text-xs text-muted">
        Server #{host.serverID} of account {host.account}
        {showsObjectName(host) && (
          <>
            , host <span className="font-mono text-fg">{host.name}</span>
          </>
        )}
        .
      </p>
      {claimed && (
        <label htmlFor={id} className="flex items-start gap-2 rounded-md bg-amber-50 p-2 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200">
          <Checkbox id={id} checked={force} onChange={(e) => setForce(e.target.checked)} className="mt-0.5" />
          <span>
            This host is claimed by {claimedBy(host)}.
            The API refuses power actions on it unless forced. Force it.
          </span>
        </label>
      )}
    </ConfirmDialog>
  );
}

/** What an acquisition through the rescue system does to the server and at the ISP. */
function RescueSteps({ host }: { host: HostDetail }) {
  return (
    <ul className="list-disc space-y-1.5 pl-4 text-xs text-muted" data-testid="rescue-steps">
      <li>
        Whatever runs on the server stops: meshi resets it into the rescue system, a hard reset, and resets it back to its
        disks.
      </li>
      <li>A server that is off is switched on for it, and off again at the end.</li>
      <li>meshi registers the account&apos;s SSH key at the ISP if it is not there. The key stays there.</li>
      <li>A rescue system someone else armed is left alone: the operation fails.</li>
      {mayBeRuledOut(host.acquisition.state) && (
        <li>If it finds something wrong, the host is ruled out until an acquisition finds it in order or someone accepts it.</li>
      )}
    </ul>
  );
}
