// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useQueryClient } from '@tanstack/react-query';
import { CircleAlert, HardDriveDownload, Hand, Power, PowerOff, RefreshCw, RotateCcw, ScanSearch, ShieldCheck, Tag, TagsIcon, Undo2, Wrench, X } from 'lucide-react';
import { useId, useState } from 'react';
import { errorMessage } from '../../api/client';
import { forgetRequestedOperation, invalidateHosts, recordOperation } from '../../api/queries';
import type { Host, HostAction, HostPatch } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { HoldNoteDialog } from '../../components/HoldNoteDialog';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Checkbox, Field, Input } from '../../components/ui/form';
import { Menu, MenuItem } from '../../components/ui/Menu';
import { useToast } from '../../components/ui/toast-context';
import { plural } from '../../lib/format';
import { heldText } from '../../lib/hold';
import { hostLabel, hostTitle, showsObjectName } from '../../lib/host';
import { isSystemLabel, validateLabelKey, validateLabelValue } from '../../lib/labels';
import { moveWaits } from '../../lib/makeReady';
import { useMultiNamespace } from '../../lib/namespace';
import { busyProblem, isClaimed } from '../../lib/power';
import { selectionEndsNewServers, selectionEndsOwnMoves } from '../../lib/newServers';
import { ACTION_HELP, ACTION_LABEL } from '../../lib/status';
import { settleAll } from '../../lib/util';
import { movesToRescue, neverThere, selectionLeavesRescue } from '../../lib/waiting';
import { skippedNote, splitByNamespace } from './permissions';

type Pending =
  | { kind: 'power'; action: HostAction }
  | { kind: 'maintenance' }
  | { kind: 'hold' }
  | { kind: 'withdraw' }
  | { kind: 'add-label' }
  | { kind: 'remove-label' }
  | null;

/** How many of the hosts an action leaves out for what they are, and that. */
const leftOut = (n: number, why: string) => (n > 0 ? `${plural(n, 'host')} skipped: ${why}` : null);

const notes = (...lines: (string | null)[]) => lines.filter((x): x is string => x !== null);

/**
 * The actions on the selected hosts. Each runs on the hosts in
 * namespaces where the principal holds its permission and says how many
 * it skipped; an action that no selected host allows is not offered.
 */
export function BulkActions({
  selected,
  matching,
  onSelectAllMatching,
  onMakeReady,
  onClear,
}: {
  selected: Host[];
  /** How many hosts match the filters (all pages) and can be selected. */
  matching: number;
  onSelectAllMatching: () => void;
  /** Opens the dialog that has these servers wait in the rescue system. It is not in here: the hosts may leave the list, and the bar, while it is open. */
  onMakeReady: (hosts: Host[]) => void;
  onClear: () => void;
}) {
  const { client: api, can } = useAuth();
  // With one namespace in use, the notes of skipped hosts name no namespace.
  const multi = useMultiNamespace();
  const where = (s: { namespaces: string[] }) => (multi ? s.namespaces : []);
  const qc = useQueryClient();
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const [pending, setPending] = useState<Pending>(null);
  // Failures of the run of the label dialog or the one that leaves
  // servers alone, shown in it: a modal dialog makes the rest of the page,
  // toasts included, inert.
  const [dialogError, setDialogError] = useState<string | null>(null);

  const n = selected.length;

  // Labels and maintenance change hosts (hosts.update); refresh and power
  // run operations (hosts.operate); power on a claimed host needs force
  // (hosts.force). Leaving a server alone is an operation that changes the
  // host: it needs both, on a host that is neither claimed nor held.
  const update = splitByNamespace(selected, (ns) => can('hosts.update', ns));
  const operate = splitByNamespace(selected, (ns) => can('hosts.operate', ns));
  const claimed = splitByNamespace(operate.allowed.filter(isClaimed), (ns) => can('hosts.force', ns));
  const powerHosts = operate.allowed.filter((h) => !claimed.skipped.includes(h));
  const both = splitByNamespace(operate.allowed, (ns) => can('hosts.update', ns));
  const holdHosts = both.allowed.filter((h) => !isClaimed(h) && !h.hold);
  // Checking again is for servers that wait in the rescue system, or did: of one
  // that nobody ever moved there it would find out nothing.
  const lookedFor = (h: Host) => h.rescue !== null && h.phase !== 'Archived' && !neverThere(h) && !movesToRescue(h);
  const checkHosts = operate.allowed.filter((h) => lookedFor(h) && !busyProblem(h));
  // A move that waits for its turn is withdrawn with the rights that ask for
  // one, and with hosts.force on a claimed host.
  const moves = both.allowed.filter(moveWaits);
  const claimedMoves = splitByNamespace(moves.filter(isClaimed), (ns) => can('hosts.force', ns));
  const waiting = moves.filter((h) => !claimedMoves.skipped.includes(h));
  const updateNotes = notes(skippedNote(update.skipped.length, 'hosts.update', where(update)));
  const operateNotes = notes(skippedNote(operate.skipped.length, 'hosts.operate', where(operate)));
  const powerNotes = [
    ...operateNotes,
    ...notes(skippedNote(claimed.skipped.length, 'hosts.force', where(claimed), 'claimed host')),
  ];
  const checkNotes = [
    ...operateNotes,
    ...notes(leftOut(operate.allowed.length - checkHosts.length, 'not in the rescue system before, or busy')),
  ];
  const withdrawNotes = [
    ...operateNotes,
    ...notes(
      skippedNote(both.skipped.length, 'hosts.update', where(both)),
      skippedNote(claimedMoves.skipped.length, 'hosts.force', where(claimedMoves), 'claimed host'),
      leftOut(both.allowed.length - moves.length, 'no move there that waits'),
    ),
  ];
  const claimedCount = both.allowed.filter(isClaimed).length;
  const heldCount = both.allowed.filter((h) => !isClaimed(h) && h.hold).length;
  const holdNotes = [
    ...operateNotes,
    ...notes(
      skippedNote(both.skipped.length, 'hosts.update', where(both)),
      heldCount > 0 ? `${plural(heldCount, 'host')} skipped: held already` : null,
      claimedCount > 0 ? `${plural(claimedCount, 'host')} skipped: claimed by a cluster` : null,
    ),
  ];

  /**
   * Runs fn on hosts and reports how it went in a toast, with the hosts
   * left out, or failures through onFailed when given.
   */
  async function run(
    what: string,
    hosts: Host[],
    skipped: string[],
    fn: (h: Host) => Promise<unknown>,
    onFailed?: (message: string) => void,
  ): Promise<boolean> {
    setBusy(true);
    try {
      const results = await settleAll(hosts, fn);
      const failed = results
        .map((r, i) => {
          const h = hosts[i];
          return r.status === 'rejected' ? `${h ? hostLabel(h) : ''}: ${errorMessage(r.reason)}` : null;
        })
        .filter((x): x is string => x !== null);
      if (failed.length === 0) {
        toast.success(`${what}: ${plural(hosts.length, 'host')}`, skipped.join('\n') || undefined);
      } else {
        const title = `${what}: ${failed.length} of ${hosts.length} failed`;
        const detail = failed.slice(0, 3).join('\n') + (failed.length > 3 ? `\n… and ${failed.length - 3} more` : '');
        if (onFailed) onFailed(`${title}\n${detail}`);
        else toast.error(title, [detail, ...skipped].join('\n'));
      }
      return failed.length === 0;
    } finally {
      setBusy(false);
      void invalidateHosts(qc);
    }
  }

  const patchAll = (what: string, patch: HostPatch, onFailed?: (message: string) => void) =>
    run(what, update.allowed, updateNotes, (h) => api.patchHost(h.namespace, h.name, patch), onFailed);
  const maintenanceOn = () => patchAll('Maintenance on', { maintenance: true });
  // It is asked about only where it ends something that meshi would do.
  const endsNew = selectionEndsNewServers(update.allowed, 'maintenance');
  const openDialog = (kind: 'add-label' | 'remove-label' | 'hold') => {
    setDialogError(null);
    setPending({ kind });
  };
  const act = async (h: Host, action: HostAction, force: boolean, params?: Record<string, string>) => {
    const answer = await api.hostAction(h.namespace, h.name, { action, ...(force ? { force } : {}), ...(params ? { params } : {}) });
    recordOperation(qc, h, answer.operation);
    return answer;
  };
  const refreshAll = () => run(ACTION_LABEL.refresh, operate.allowed, operateNotes, (h) => act(h, 'refresh', false));
  // Accept is not offered here: it takes one host as it is, for a reason
  // of its own. A host with neither a login of its own nor SSH settings of
  // its account is refused, and the toast says so.
  const acquireAll = () => run(ACTION_LABEL.acquire, operate.allowed, operateNotes, (h) => act(h, 'acquire', false));
  // A release is not offered here: it frees a host for what may erase its
  // disks, so each is decided on its own page. The answer to a hold is
  // that it was taken up: no host is held yet, and it can still fail.
  const holdAll = (note: string) =>
    run('Asked to leave alone', holdHosts, holdNotes, (h) => act(h, 'hold', false, note ? { note } : undefined), setDialogError);
  const checkAll = () => run('Check again', checkHosts, checkNotes, (h) => act(h, 'inspect', false));
  // The operation that the person saw waiting, and only while it waits: one that
  // began meanwhile is not cancelled half way.
  const withdrawAll = () =>
    run('Withdrew the move', waiting, withdrawNotes, async (h) => {
      await api.withdrawOperation(h.namespace, h.name, h.lastOperation?.id ?? '');
      forgetRequestedOperation(qc, h);
    });
  // Force goes only where hosts.force is held: elsewhere the API refuses it.
  const powerAll = (action: HostAction, force: boolean) =>
    run(ACTION_LABEL[action], powerHosts, powerNotes, (h) => act(h, action, force && can('hosts.force', h.namespace)));

  const userLabelKeys = [...new Set(update.allowed.flatMap((h) => Object.keys(h.labels).filter((k) => !isSystemLabel(k))))].sort();
  const noPower = powerHosts.length === 0 ? 'needs hosts.force' : undefined;

  return (
    <div
      role="toolbar"
      aria-label="Bulk actions"
      data-testid="bulk-actions"
      className="flex flex-wrap items-center gap-2 border-b border-border bg-accent-soft/50 px-3 py-2"
    >
      <span className="text-sm font-medium text-accent-text" aria-live="polite">
        {plural(n, 'host')} selected
      </span>
      {n < matching && (
        <button type="button" className="cursor-pointer text-xs text-accent-text underline-offset-2 hover:underline" onClick={onSelectAllMatching}>
          Select all {matching}
        </button>
      )}
      <span className="mx-1 h-4 w-px bg-border-strong" aria-hidden />
      {update.allowed.length > 0 && (
        <>
          <Button size="sm" icon={<Wrench className="size-3.5" />} disabled={busy} onClick={() => (endsNew ? setPending({ kind: 'maintenance' }) : void maintenanceOn())}>
            Maintenance on
          </Button>
          <Button size="sm" disabled={busy} onClick={() => void patchAll('Maintenance off', { maintenance: false })}>
            Maintenance off
          </Button>
        </>
      )}
      {operate.allowed.length > 0 && (
        <Button size="sm" icon={<RefreshCw className="size-3.5" />} disabled={busy} onClick={() => void refreshAll()}>
          Refresh
        </Button>
      )}
      {operate.allowed.length > 0 && (
        <Button
          size="sm"
          icon={<ShieldCheck className="size-3.5" />}
          disabled={busy}
          title={ACTION_HELP.acquire}
          onClick={() => void acquireAll()}
        >
          {ACTION_LABEL.acquire}
        </Button>
      )}
      {both.allowed.length > 0 && (
        <Button size="sm" icon={<HardDriveDownload className="size-3.5" />} disabled={busy} title={MAKE_READY_HELP} onClick={() => onMakeReady(selected)}>
          Make ready for an install…
        </Button>
      )}
      {waiting.length > 0 && (
        <Button size="sm" icon={<Undo2 className="size-3.5" />} disabled={busy} onClick={() => setPending({ kind: 'withdraw' })}>
          Withdraw moves…
        </Button>
      )}
      {operate.allowed.some(lookedFor) && (
        <Button
          size="sm"
          icon={<ScanSearch className="size-3.5" />}
          disabled={busy || checkHosts.length === 0}
          title="Looks now whether these servers are in the rescue system. Nothing restarts."
          onClick={() => void checkAll()}
        >
          Check again
        </Button>
      )}
      {both.allowed.length > 0 && (
        <Button
          size="sm"
          icon={<Hand className="size-3.5" />}
          disabled={busy || holdHosts.length === 0}
          title={holdHosts.length === 0 ? holdNotes.join('\n') : ACTION_HELP.hold}
          onClick={() => openDialog('hold')}
        >
          Leave alone…
        </Button>
      )}
      {update.allowed.length > 0 && (
        <Menu label="Labels" size="sm" icon={<TagsIcon className="size-3.5" />} disabled={busy}>
          <MenuItem icon={<Tag className="size-3.5" />} onSelect={() => openDialog('add-label')}>
            Add or set a label…
          </MenuItem>
          <MenuItem icon={<X className="size-3.5" />} onSelect={() => openDialog('remove-label')}>
            Remove a label…
          </MenuItem>
        </Menu>
      )}
      {operate.allowed.length > 0 && (
        <Menu label="Power" size="sm" icon={<Power className="size-3.5" />} disabled={busy}>
          <MenuItem icon={<Power className="size-3.5" />} disabled={Boolean(noPower)} hint={noPower} onSelect={() => setPending({ kind: 'power', action: 'power-on' })}>
            Power on…
          </MenuItem>
          <MenuItem icon={<PowerOff className="size-3.5" />} disabled={Boolean(noPower)} hint={noPower} onSelect={() => setPending({ kind: 'power', action: 'power-off' })}>
            Power off…
          </MenuItem>
          <MenuItem icon={<RotateCcw className="size-3.5" />} disabled={Boolean(noPower)} hint={noPower} onSelect={() => setPending({ kind: 'power', action: 'reboot' })}>
            Reboot…
          </MenuItem>
        </Menu>
      )}
      <Button size="sm" variant="ghost" className="ml-auto" onClick={onClear} disabled={busy}>
        Clear selection
      </Button>

      {pending?.kind === 'power' && (
        <PowerConfirm
          action={pending.action}
          hosts={powerHosts}
          claimed={claimed.allowed.length}
          notes={powerNotes}
          busy={busy}
          onClose={() => setPending(null)}
          onConfirm={(force) => {
            void powerAll(pending.action, force).then(() => setPending(null));
          }}
        />
      )}
      {pending?.kind === 'maintenance' && (
        <ConfirmDialog
          open
          onClose={() => setPending(null)}
          onConfirm={() => void maintenanceOn().then(() => setPending(null))}
          busy={busy}
          title={`Maintenance on for ${plural(update.allowed.length, 'host')}?`}
          confirmLabel="Maintenance on"
        >
          <p>A host in maintenance is not given to clusters.</p>
          {endsNew && (
            <p className="font-medium" data-testid="ends-new-servers">
              {endsNew}
            </p>
          )}
          <HostNames hosts={update.allowed} />
          <SkippedNotes notes={updateNotes} />
        </ConfirmDialog>
      )}
      {pending?.kind === 'hold' && (
        <HoldNoteDialog
          title={`Leave ${plural(holdHosts.length, 'server')} alone?`}
          description="Nothing is installed on them, whatever else is asked, until someone releases them, each on its page. They stay in the inventory, and you can still look at them and restart them."
          confirmLabel={holdHosts.length === 1 ? 'Leave it alone' : 'Leave them alone'}
          busy={busy}
          error={dialogError}
          onClose={() => setPending(null)}
          onHold={(note) => {
            setDialogError(null);
            void holdAll(note).then((ok) => ok && setPending(null));
          }}
        >
          <EndsReturns hosts={holdHosts} action="hold" />
          <HostNames hosts={holdHosts} />
          <SkippedNotes notes={holdNotes} />
        </HoldNoteDialog>
      )}
      {pending?.kind === 'withdraw' && (
        <ConfirmDialog
          open
          onClose={() => setPending(null)}
          onConfirm={() => void withdrawAll().then(() => setPending(null))}
          busy={busy}
          ready={waiting.length > 0}
          title={waiting.length === 1 ? 'Withdraw the move to the rescue system?' : `Withdraw ${waiting.length} moves to the rescue system?`}
          confirmLabel="Withdraw"
        >
          {waiting.length > 0 ? (
            <>
              <p>
                {waiting.length === 1 ? 'It has' : 'They have'} not begun: {waiting.length === 1 ? 'the server stays' : 'the servers stay'} as{' '}
                {waiting.length === 1 ? 'it is' : 'they are'}. What was decided about the disks stays, too. A move that begins before this
                reaches it goes on.
              </p>
              <EndsReturns hosts={waiting} action="withdraw" />
              <HostNames hosts={waiting} />
            </>
          ) : (
            <p>None of them waits for its turn any more. A move that has begun goes on.</p>
          )}
          <SkippedNotes notes={withdrawNotes} />
        </ConfirmDialog>
      )}
      {pending?.kind === 'add-label' && (
        <LabelDialog
          mode="add"
          count={update.allowed.length}
          notes={updateNotes}
          busy={busy}
          error={dialogError}
          suggestions={userLabelKeys}
          onClose={() => setPending(null)}
          onApply={(key, value) => {
            setDialogError(null);
            void patchAll(`Label ${key}=${value}`, { labels: { [key]: value } }, setDialogError).then((ok) => ok && setPending(null));
          }}
        />
      )}
      {pending?.kind === 'remove-label' && (
        <LabelDialog
          mode="remove"
          count={update.allowed.length}
          notes={updateNotes}
          busy={busy}
          error={dialogError}
          suggestions={userLabelKeys}
          onClose={() => setPending(null)}
          onApply={(key) => {
            setDialogError(null);
            void patchAll(`Removed label ${key}`, { labels: { [key]: null } }, setDialogError).then((ok) => ok && setPending(null));
          }}
        />
      )}
    </div>
  );
}

const MAKE_READY_HELP = "Shuts the servers down, starts the ISP's rescue system and leaves them there, ready for an install. The dialog says first which, and what may happen to their disks.";

/** Which selected hosts an action leaves out, and why. */
function SkippedNotes({ notes }: { notes: string[] }) {
  if (notes.length === 0) return null;
  return (
    <ul className="space-y-0.5 text-xs text-muted" aria-label="Skipped hosts">
      {notes.map((t) => (
        <li key={t}>{t}</li>
      ))}
    </ul>
  );
}

/** The hosts an action runs on: the first few, and how many more. */
function HostNames({ hosts }: { hosts: Host[] }) {
  const shown = hosts.slice(0, 8);
  return (
    <ul aria-label="Hosts" className="max-h-40 overflow-y-auto rounded-md border border-border bg-surface-2/50 px-3 py-2 font-mono text-xs">
      {shown.map((h) => (
        <li key={`${h.namespace}/${h.name}`}>
          {hostTitle(h)}
          {showsObjectName(h) && <span className="text-muted"> ({h.name})</span>}
        </li>
      ))}
      {hosts.length > shown.length && <li className="text-muted">… and {hosts.length - shown.length} more</li>}
    </ul>
  );
}

/** Who holds which of the hosts an action runs on, and why: whoever switches their power reads it first. */
function HeldSentences({ hosts }: { hosts: Host[] }) {
  const held = hosts.filter((h) => h.hold);
  if (held.length === 0) return null;
  const shown = held.slice(0, 8);
  return (
    <ul aria-label="Held hosts" className="space-y-0.5 font-medium">
      {shown.map((h) => (
        <li key={`${h.namespace}/${h.name}`} className="break-words">
          {heldText(h)}.{h.hold?.note && <span className="font-normal"> “{h.hold.note}”</span>}
        </li>
      ))}
      {held.length > shown.length && <li>… and {held.length - shown.length} more are held.</li>}
    </ul>
  );
}

/** That meshi does not move servers of the selection to the rescue system by itself then, back or as new ones. */
function EndsReturns({ hosts, action }: { hosts: Host[]; action: HostAction | 'withdraw' }) {
  const text = selectionEndsOwnMoves(hosts, action);
  return text ? (
    <p className="font-medium" data-testid="ends-returns">
      {text}
    </p>
  ) : null;
}

function PowerConfirm({
  action,
  hosts,
  claimed,
  notes,
  busy,
  onClose,
  onConfirm,
}: {
  action: HostAction;
  hosts: Host[];
  /** How many of hosts are claimed (and may be forced). */
  claimed: number;
  /** The hosts left out, and why. */
  notes: string[];
  busy: boolean;
  onClose: () => void;
  onConfirm: (force: boolean) => void;
}) {
  const [force, setForce] = useState(false);
  const id = useId();
  const leaves = selectionLeavesRescue(hosts, action);
  return (
    <ConfirmDialog
      open
      onClose={onClose}
      onConfirm={() => onConfirm(force)}
      busy={busy}
      danger={action !== 'power-on'}
      title={`${ACTION_LABEL[action]} ${plural(hosts.length, 'host')}?`}
      confirmLabel={ACTION_LABEL[action]}
    >
      <HeldSentences hosts={hosts} />
      <p>{ACTION_HELP[action]}</p>
      {leaves && (
        <p className="font-medium" data-testid="leaves-rescue">
          {leaves}
        </p>
      )}
      <EndsReturns hosts={hosts} action={action} />
      <HostNames hosts={hosts} />
      <SkippedNotes notes={notes} />
      {claimed > 0 && (
        <label htmlFor={id} className="flex items-start gap-2 rounded-md bg-amber-50 p-2 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200">
          <Checkbox id={id} checked={force} onChange={(e) => setForce(e.target.checked)} className="mt-0.5" />
          <span>
            {plural(claimed, 'host is', 'hosts are')} claimed by a cluster. The API refuses power actions on claimed hosts
            unless forced. Force it.
          </span>
        </label>
      )}
    </ConfirmDialog>
  );
}

function LabelDialog({
  mode,
  count,
  notes,
  busy,
  error,
  suggestions,
  onClose,
  onApply,
}: {
  mode: 'add' | 'remove';
  count: number;
  /** The hosts left out, and why. */
  notes: string[];
  busy: boolean;
  /** Which hosts refused, from the last try. */
  error: string | null;
  suggestions: string[];
  onClose: () => void;
  onApply: (key: string, value: string) => void;
}) {
  const id = useId();
  const [key, setKey] = useState('');
  const [value, setValue] = useState('');
  const [touched, setTouched] = useState(false);
  const keyError = touched ? validateLabelKey(key.trim()) : null;
  const valueError = touched && mode === 'add' ? validateLabelValue(value.trim()) : null;
  return (
    <Dialog
      open
      onClose={onClose}
      busy={busy}
      size="sm"
      title={mode === 'add' ? `Set a label on ${plural(count, 'host')}` : `Remove a label from ${plural(count, 'host')}`}
      onSubmit={() => {
        setTouched(true);
        if (validateLabelKey(key.trim()) || (mode === 'add' && validateLabelValue(value.trim()))) return;
        onApply(key.trim(), value.trim());
      }}
      footer={
        <>
          <Button onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button type="submit" variant={mode === 'add' ? 'primary' : 'danger'} loading={busy}>
            {mode === 'add' ? 'Set label' : 'Remove label'}
          </Button>
        </>
      }
    >
      <div className="grid gap-3">
        {error && (
          <p
            role="alert"
            className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs break-words whitespace-pre-line text-rose-800 dark:bg-rose-500/10 dark:text-rose-300"
          >
            <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            <span className="min-w-0">{error}</span>
          </p>
        )}
        <SkippedNotes notes={notes} />
        <Field id={`${id}-key`} label="Key" error={keyError} help="e.g. role or example.com/team">
          <Input
            {...fieldAria(`${id}-key`, keyError, true)}
            mono
            list={`${id}-keys`}
            value={key}
            autoComplete="off"
            onChange={(e) => setKey(e.target.value)}
          />
          <datalist id={`${id}-keys`}>
            {suggestions.map((k) => (
              <option key={k} value={k} />
            ))}
          </datalist>
        </Field>
        {mode === 'add' && (
          <Field id={`${id}-value`} label="Value" error={valueError}>
            <Input {...fieldAria(`${id}-value`, valueError)} mono value={value} autoComplete="off" onChange={(e) => setValue(e.target.value)} />
          </Field>
        )}
      </div>
    </Dialog>
  );
}
