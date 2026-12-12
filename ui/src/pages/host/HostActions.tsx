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
import { ACTION_HELP, ACTION_LABEL, isOperationActive } from '../../lib/status';

/** How an action is confirmed: not at all, with a dialog, or by typing the host's name. */
const CONFIRM: Record<HostAction, 'none' | 'dialog' | 'type'> = {
  refresh: 'none',
  inspect: 'none',
  'power-on': 'none',
  'power-off': 'dialog',
  reboot: 'dialog',
  'power-off-hard': 'type',
  reset: 'type',
};

const POWER: HostAction[] = ['power-on', 'power-off', 'power-off-hard', 'reboot', 'reset'];

export function HostActions({ host }: { host: HostDetail }) {
  const toast = useToast();
  const mutation = useHostAction();
  const [confirm, setConfirm] = useState<HostAction | null>(null);

  const caps = host.accountCapabilities;
  const active = isOperationActive(host.lastOperation?.state);
  const canPower = caps.includes('power');
  const canDescribe = caps.length === 0 || caps.includes('describe');
  const claimed = host.phase === 'Claimed';
  const busyReason = active ? 'An operation is running on this host' : undefined;
  const powerReason = busyReason ?? (canPower ? undefined : "The account's provider cannot switch power");

  const run = (action: HostAction, force = false) => {
    mutation.mutate(
      { host, action, force },
      {
        onSuccess: () => {
          toast.success(`${ACTION_LABEL[action]} requested`, `${host.name}: the operation runs in the background.`);
          setConfirm(null);
        },
        onError: (err) => toast.error(`${ACTION_LABEL[action]} was refused`, errorMessage(err)),
      },
    );
  };

  const request = (action: HostAction) => {
    // A claimed host needs force for power actions: always ask then.
    if (CONFIRM[action] === 'none' && !(claimed && POWER.includes(action))) run(action);
    else setConfirm(action);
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
        <MenuItem danger icon={<ZapOff className="size-3.5" />} onSelect={() => setConfirm('power-off-hard')}>
          Power off (hard)…
        </MenuItem>
        <MenuItem danger icon={<Zap className="size-3.5" />} onSelect={() => setConfirm('reset')}>
          Reset…
        </MenuItem>
      </Menu>

      {confirm && (
        <ActionConfirm
          action={confirm}
          host={host}
          busy={mutation.isPending}
          onClose={() => setConfirm(null)}
          onConfirm={(force) => run(confirm, force)}
        />
      )}
    </div>
  );
}

function ActionConfirm({
  action,
  host,
  busy,
  onClose,
  onConfirm,
}: {
  action: HostAction;
  host: HostDetail;
  busy: boolean;
  onClose: () => void;
  onConfirm: (force: boolean) => void;
}) {
  const id = useId();
  const [force, setForce] = useState(false);
  const claimed = host.phase === 'Claimed' && POWER.includes(action);
  const hard = CONFIRM[action] === 'type';
  return (
    <ConfirmDialog
      open
      onClose={onClose}
      onConfirm={() => onConfirm(force)}
      busy={busy}
      danger={action !== 'power-on'}
      title={`${ACTION_LABEL[action]} ${host.name}?`}
      confirmLabel={ACTION_LABEL[action]}
      typeToConfirm={hard ? host.name : undefined}
    >
      <p>{ACTION_HELP[action]}</p>
      {host.serverName && (
        <p className="text-xs text-muted">
          Server <span className="font-medium text-fg">{host.serverName}</span> (#{host.serverID}) of account {host.account}.
        </p>
      )}
      {claimed && (
        <label htmlFor={id} className="flex items-start gap-2 rounded-md bg-amber-50 p-2 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200">
          <Checkbox id={id} checked={force} onChange={(e) => setForce(e.target.checked)} className="mt-0.5" />
          <span>
            This host is claimed by {host.consumer ? `${host.consumer.kind} ${host.consumer.namespace}/${host.consumer.name}` : 'a cluster'}.
            The API refuses power actions on it unless forced. Force it.
          </span>
        </label>
      )}
    </ConfirmDialog>
  );
}
