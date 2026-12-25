// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { EllipsisVertical, Hand, HardDriveDownload, KeyRound, LifeBuoy, Power, PowerOff, RefreshCw, RotateCcw, ScanSearch, Zap, ZapOff } from 'lucide-react';
import { useId, useState } from 'react';
import { useNavigate } from 'react-router';
import { errorMessage } from '../../api/client';
import { useAccounts, useHostAction, useHostDisks } from '../../api/queries';
import type { AcquireRescueParams, HostAction, HostDetail } from '../../api/types';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { Button } from '../../components/ui/Button';
import { Checkbox } from '../../components/ui/form';
import { Menu, MenuItem, MenuSeparator } from '../../components/ui/Menu';
import { useToast } from '../../components/ui/toast-context';
import { mayBeRuledOut } from '../../lib/acquisition';
import { disksVersion } from '../../lib/disks';
import { heldText } from '../../lib/hold';
import { hostTitle, showsObjectName } from '../../lib/host';
import { installProblem } from '../../lib/install';
import { busyProblem, claimedBy, POWER, powerProblem } from '../../lib/power';
import { newHostKeyPath, newHostKeyProblem, rescueProblem } from '../../lib/rescue';
import { RESET_HELP, RESET_LABEL, resetAsk, shutdownSteps, type ResetAsk } from '../../lib/shutdown';
import { ACTION_HELP, ACTION_LABEL } from '../../lib/status';
import { decidesThen, keepsDataText, leavesRescue, mayBeInRescue, rescueRequired, rescueUnknown, type RescueThen } from '../../lib/waiting';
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

/**
 * The operations of a host, for a principal with hosts.operate in its
 * namespace. canUpdate says whether they hold hosts.update there too,
 * which leaving the server alone and an acquisition through the rescue
 * system need, and canForce hosts.force: power actions on a claimed host
 * need it. canInstall says whether they hold hosts.install: installing an
 * operating system needs it. canWriteAccount says whether they hold
 * accounts.write: where a setting of the account keeps the rescue system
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
  const canDescribe = caps.length === 0 || caps.includes('describe');
  const claimed = host.phase === 'Claimed';
  const busyReason = busyProblem(host);
  const powerReason = powerProblem(host, canForce);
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
  const run = (action: HostAction, force = false, inDialog = false, params: AcquireRescueParams = {}) => {
    setConfirmError(null);
    mutation.mutate(
      // The API checks the name that was typed for this one too.
      { host, action, force, ...(action === 'acquire-rescue' ? { confirm: host.name, params: { ...params } } : {}) },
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
    // a held one reads first who left it alone, or one that leaves the
    // rescue system what starts then: always ask then.
    if (CONFIRM[action] === 'none' && !((claimed || host.hold || leavesRescue(host, action)) && POWER.includes(action))) run(action);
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
          disabled={busyReason !== undefined || mutation.isPending}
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
          disabled={busyReason !== undefined || mutation.isPending}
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
            Open the account&apos;s settings…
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
          onConfirm={(force, params) => run(confirm, force, true, params)}
        />
      )}
    </div>
  );
}

/**
 * Asks before an action: what it does to the server, and for the hardest ones
 * the host's object name. An acquisition through the rescue system also asks
 * what becomes of the server then, and whether one that does not shut down may
 * be reset: its parameters go to onConfirm. makeReady starts at the answer that
 * it stays there. fromDisks is a reset of a server that is in the rescue system,
 * or may be, asked for by what it does there.
 */
export function ActionConfirm({
  action,
  fromDisks = false,
  makeReady = false,
  host,
  busy,
  error,
  canForce,
  onClose,
  onConfirm,
}: {
  action: HostAction;
  fromDisks?: boolean;
  makeReady?: boolean;
  host: HostDetail;
  busy: boolean;
  error: string | null;
  canForce: boolean;
  onClose: () => void;
  onConfirm: (force: boolean, params: AcquireRescueParams) => void;
}) {
  const id = useId();
  const throughRescue = action === 'acquire-rescue';
  const [force, setForce] = useState(false);
  const [then, setThen] = useState<RescueThen>(makeReady ? 'wait' : 'back');
  // What the person allowed: where the host changes meanwhile, and another
  // box stands there, that one is not ticked.
  const [allowed, setAllowed] = useState<ResetAsk>('none');
  const disks = useHostDisks(host.namespace, host.name, throughRescue ? disksVersion(host) : null);
  const nothingToLose = disks.data?.nothingToLose ?? false;
  const reset = throughRescue ? resetAsk(host, nothingToLose) : 'none';
  const mayReset = reset !== 'none' && allowed === reset;
  const claimed = canForce && host.phase === 'Claimed' && POWER.includes(action);
  const hard = CONFIRM[action] === 'type';
  const leaves = fromDisks ? '' : leavesRescue(host, action);
  return (
    <ConfirmDialog
      open
      onClose={onClose}
      onConfirm={() => onConfirm(force, { then, ...(mayReset ? { hard: 'true' } : {}) })}
      ready={reset !== 'must' || mayReset}
      busy={busy}
      error={error}
      danger={action !== 'power-on'}
      title={
        makeReady
          ? `Make ${hostTitle(host)} ready for an install?`
          : throughRescue
            ? `Acquire ${hostTitle(host)} through the rescue system?`
            : fromDisks
              ? `Start ${hostTitle(host)} from its disks?`
              : `${ACTION_LABEL[action]} ${hostTitle(host)}?`
      }
      confirmLabel={fromDisks ? 'Start from its disks' : makeReady && then === 'wait' ? 'Make ready' : ACTION_LABEL[action]}
      typeToConfirm={hard ? host.name : undefined}
      typeToConfirmWhat="the host's object name"
    >
      {host.hold && (
        <p className="font-medium break-words" data-testid="held-sentence">
          {heldText(host)}.{host.hold.note && <span className="font-normal"> “{host.hold.note}”</span>}
        </p>
      )}
      {fromDisks && rescueUnknown(host) ? (
        <p>
          meshi does not know which system the server runs: it may be the rescue system. meshi resets it at once, and it starts from its
          disks. If its own system runs already, that is not asked to shut down: stop your databases first.
        </p>
      ) : fromDisks ? (
        <p>
          The old system starts again. The server is not ready for an install then. meshi resets it at once, and whatever runs in the
          rescue system stops.
        </p>
      ) : (
        <p>{ACTION_HELP[action]}</p>
      )}
      {leaves && (
        <p className="font-medium" data-testid="leaves-rescue">
          {leaves}
        </p>
      )}
      {throughRescue && (
        <>
          <Afterwards host={host} then={then} onThen={setThen} />
          {then === 'wait' && <DecidesThen host={host} />}
          <RescueSteps host={host} then={then} nothingToLose={nothingToLose} />
          {reset !== 'none' && <ResetBox ask={reset} checked={mayReset} onChange={(on) => setAllowed(on ? reset : 'none')} />}
        </>
      )}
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

/** What becomes of the server after an acquisition through the rescue system, and what each means. */
function Afterwards({ host, then, onThen }: { host: HostDetail; then: RescueThen; onThen: (then: RescueThen) => void }) {
  const id = useId();
  const choice = (value: RescueThen, label: string, help: string) => (
    <div className="flex items-start gap-2">
      <input
        type="radio"
        id={`${id}-${value}`}
        name={`${id}-then`}
        checked={then === value}
        onChange={() => onThen(value)}
        aria-describedby={`${id}-${value}-help`}
        className="mt-1 size-3.5 shrink-0 accent-[var(--c-accent)]"
      />
      <div>
        <label htmlFor={`${id}-${value}`}>{label}</label>
        <p id={`${id}-${value}-help`} className="text-xs text-muted">
          {help}
        </p>
      </div>
    </div>
  );
  return (
    <fieldset className="space-y-1.5" data-testid="rescue-then">
      <legend className="mb-1 font-medium">Afterwards</legend>
      {choice(
        'back',
        'Start it from its disks again',
        host.power === 'off' ? 'It is off now, and is switched off again at the end.' : 'Its own system runs again.',
      )}
      {choice(
        'wait',
        'Leave it in the rescue system, ready for an install',
        `Its own system does not run then. Whoever has the account's key gets in as root; password logins are off.${
          host.provider === 'hetzner-cloud' ? ' It costs the same as a running server.' : ''
        }`,
      )}
    </fieldset>
  );
}

/**
 * That a server which waits is not all that its account asks for: somebody
 * decides about its disks as well. In every account, that the move is no way to
 * an install that keeps the data.
 */
function DecidesThen({ host }: { host: HostDetail }) {
  const keeps = keepsDataText(host);
  if (keeps) {
    return (
      <p className="font-medium" data-testid="then-decide">
        {keeps}
      </p>
    );
  }
  const decides = rescueRequired(host) ? decidesThen(host) : 'no';
  if (decides === 'no' || decides === 'again') return null;
  return (
    <p data-testid="then-decide">
      {decides === 'yes'
        ? 'Then somebody decides about its disks: until that the host stays Pending.'
        : 'meshi looks at its disks there. If they are not empty, somebody decides about them then: until that the host stays Pending.'}
    </p>
  );
}

/** What an acquisition through the rescue system does to the server and at the ISP. */
function RescueSteps({ host, then, nothingToLose }: { host: HostDetail; then: RescueThen; nothingToLose: boolean }) {
  return (
    <ul className="list-disc space-y-1.5 pl-4 text-xs text-muted" data-testid="rescue-steps">
      {shutdownSteps(host, nothingToLose, then === 'back').map((step) => (
        <li key={step}>{step}</li>
      ))}
      {mayBeInRescue(host) && <li>If it fails, or somebody cancels it, meshi does not start the server from its disks.</li>}
      <li>meshi registers the account&apos;s SSH key at the ISP if it is not there. The key stays there.</li>
      <li>A rescue system someone else armed is left alone: the operation fails.</li>
      {mayBeRuledOut(host.acquisition.state) && (
        <li>If it finds something wrong, the host is ruled out until an acquisition finds it in order or someone accepts it.</li>
      )}
    </ul>
  );
}

/** The permission to reset a server that does not shut down, or whose shutdown nobody could follow. */
function ResetBox({ ask, checked, onChange }: { ask: Exclude<ResetAsk, 'none'>; checked: boolean; onChange: (checked: boolean) => void }) {
  const id = useId();
  return (
    <div
      className="flex items-start gap-2 rounded-md bg-amber-50 p-2 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200"
      data-testid="rescue-hard"
      data-ask={ask}
    >
      <Checkbox
        id={id}
        checked={checked}
        required={ask === 'must'}
        onChange={(e) => onChange(e.target.checked)}
        aria-describedby={`${id}-help`}
        className="mt-0.5"
      />
      <div className="space-y-1">
        <label htmlFor={id} className="block font-medium">
          {RESET_LABEL[ask]}
        </label>
        <p id={`${id}-help`}>{RESET_HELP[ask]}</p>
      </div>
    </div>
  );
}
