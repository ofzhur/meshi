// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { EllipsisVertical, Power, PowerOff, RefreshCw, RotateCcw, ScanSearch, Zap, ZapOff } from 'lucide-react';
import { useId, useState } from 'react';
import { errorMessage } from '../../api/client';
import { useHostAction } from '../../api/queries';
import type { HostAction, HostDetail } from '../../api/types';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { Button } from '../../components/ui/Button';
import { Checkbox } from '../../components/ui/form';
import { Menu, MenuItem } from '../../components/ui/Menu';
import { useToast } from '../../components/ui/toast-context';
import { hostTitle, showsObjectName } from '../../lib/host';
import { ACTION_HELP, ACTION_LABEL, isOperationActive } from '../../lib/status';

/** How an action is confirmed: not at all, with a dialog, or by typing the host's object name. */
const CONFIRM: Record<HostAction, 'none' | 'dialog' | 'type'> = {
  refresh: 'none',
  inspect: 'none',
  'power-on': 'none',
  'power-off': 'dialog',
  reboot: 'dialog',
  'power-off-hard': 'type',
  reset: 'type',
  // Asked for in the Acquisition panel, not here.
  acquire: 'none',
  accept: 'none',
  // Asked for in the Server panel's reverse DNS dialog, not here.
  'set-rdns': 'none',
};

const POWER: HostAction[] = ['power-on', 'power-off', 'power-off-hard', 'reboot', 'reset'];

/** Who claimed a host, for the sentences about force. */
function claimedBy(host: HostDetail): string {
  return host.consumer ? `${host.consumer.kind} ${host.consumer.namespace}/${host.consumer.name}` : 'a cluster';
}

/**
 * The operations of a host, for a principal with hosts.operate in its
 * namespace. canForce says whether they hold hosts.force there too: power
 * actions on a claimed host need it.
 */
export function HostActions({ host, canForce }: { host: HostDetail; canForce: boolean }) {
  const toast = useToast();
  const mutation = useHostAction();
  const [confirm, setConfirm] = useState<HostAction | null>(null);
  const [confirmError, setConfirmError] = useState<string | null>(null);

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

  /** Runs an action; one confirmed in a dialog reports a refusal there. */
  const run = (action: HostAction, force = false, inDialog = false) => {
    setConfirmError(null);
    mutation.mutate(
      { host, action, force },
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
    // A claimed host needs force for power actions: always ask then.
    if (CONFIRM[action] === 'none' && !(claimed && POWER.includes(action))) run(action);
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
        disabled={Boolean(powerReason) || mutation.isPending}
        data-testid="danger-menu"
      >
        <MenuItem danger icon={<ZapOff className="size-3.5" />} onSelect={() => ask('power-off-hard')}>
          Power off (hard)…
        </MenuItem>
        <MenuItem danger icon={<Zap className="size-3.5" />} onSelect={() => ask('reset')}>
          Reset…
        </MenuItem>
      </Menu>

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

function ActionConfirm({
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
      title={`${ACTION_LABEL[action]} ${hostTitle(host)}?`}
      confirmLabel={ACTION_LABEL[action]}
      typeToConfirm={hard ? host.name : undefined}
      typeToConfirmWhat="the host's object name"
    >
      <p>{ACTION_HELP[action]}</p>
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
