// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useQueryClient } from '@tanstack/react-query';
import { CircleAlert, Power, PowerOff, RefreshCw, RotateCcw, Tag, TagsIcon, Wrench, X } from 'lucide-react';
import { useId, useState } from 'react';
import { errorMessage } from '../../api/client';
import { invalidateHosts, recordOperation } from '../../api/queries';
import type { Host, HostAction, HostPatch } from '../../api/types';
import { useApi } from '../../auth/auth-context';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Checkbox, Field, Input } from '../../components/ui/form';
import { Menu, MenuItem } from '../../components/ui/Menu';
import { useToast } from '../../components/ui/toast-context';
import { plural } from '../../lib/format';
import { isSystemLabel, validateLabelKey, validateLabelValue } from '../../lib/labels';
import { ACTION_HELP, ACTION_LABEL } from '../../lib/status';
import { settleAll } from '../../lib/util';

type Pending =
  | { kind: 'power'; action: HostAction }
  | { kind: 'add-label' }
  | { kind: 'remove-label' }
  | null;

export function BulkActions({
  selected,
  matching,
  onSelectAllMatching,
  onClear,
}: {
  selected: Host[];
  /** How many hosts match the filters (all pages). */
  matching: number;
  onSelectAllMatching: () => void;
  onClear: () => void;
}) {
  const api = useApi();
  const qc = useQueryClient();
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const [pending, setPending] = useState<Pending>(null);
  // Failures of the label dialog's run, shown in it: a modal dialog makes
  // the rest of the page, toasts included, inert.
  const [labelError, setLabelError] = useState<string | null>(null);

  const n = selected.length;

  /**
   * Runs fn on every selected host and reports how it went in a toast,
   * or failures through onFailed when given.
   */
  async function run(
    what: string,
    fn: (h: Host) => Promise<unknown>,
    onFailed?: (message: string) => void,
  ): Promise<boolean> {
    setBusy(true);
    const hosts = selected.slice();
    try {
      const results = await settleAll(hosts, fn);
      const failed = results
        .map((r, i) => (r.status === 'rejected' ? `${hosts[i]?.name ?? ''}: ${errorMessage(r.reason)}` : null))
        .filter((x): x is string => x !== null);
      if (failed.length === 0) {
        toast.success(`${what}: ${plural(hosts.length, 'host')}`);
      } else {
        const title = `${what}: ${failed.length} of ${hosts.length} failed`;
        const detail = failed.slice(0, 3).join('\n') + (failed.length > 3 ? `\n… and ${failed.length - 3} more` : '');
        if (onFailed) onFailed(`${title}\n${detail}`);
        else toast.error(title, detail);
      }
      return failed.length === 0;
    } finally {
      setBusy(false);
      void invalidateHosts(qc);
    }
  }

  const patchAll = (what: string, patch: HostPatch, onFailed?: (message: string) => void) =>
    run(what, (h) => api.patchHost(h.namespace, h.name, patch), onFailed);
  const openLabelDialog = (kind: 'add-label' | 'remove-label') => {
    setLabelError(null);
    setPending({ kind });
  };
  const actAll = (action: HostAction, force = false) =>
    run(ACTION_LABEL[action], async (h) => {
      const answer = await api.hostAction(h.namespace, h.name, force ? { action, force } : { action });
      recordOperation(qc, h, answer.operation);
      return answer;
    });

  const claimed = selected.filter((h) => h.phase === 'Claimed');
  const userLabelKeys = [...new Set(selected.flatMap((h) => Object.keys(h.labels).filter((k) => !isSystemLabel(k))))].sort();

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
      <Button size="sm" icon={<Wrench className="size-3.5" />} disabled={busy} onClick={() => void patchAll('Maintenance on', { maintenance: true })}>
        Maintenance on
      </Button>
      <Button size="sm" disabled={busy} onClick={() => void patchAll('Maintenance off', { maintenance: false })}>
        Maintenance off
      </Button>
      <Button size="sm" icon={<RefreshCw className="size-3.5" />} disabled={busy} onClick={() => void actAll('refresh')}>
        Refresh
      </Button>
      <Menu label="Labels" size="sm" icon={<TagsIcon className="size-3.5" />} disabled={busy}>
        <MenuItem icon={<Tag className="size-3.5" />} onSelect={() => openLabelDialog('add-label')}>
          Add or set a label…
        </MenuItem>
        <MenuItem icon={<X className="size-3.5" />} onSelect={() => openLabelDialog('remove-label')}>
          Remove a label…
        </MenuItem>
      </Menu>
      <Menu label="Power" size="sm" icon={<Power className="size-3.5" />} disabled={busy}>
        <MenuItem icon={<Power className="size-3.5" />} onSelect={() => setPending({ kind: 'power', action: 'power-on' })}>
          Power on…
        </MenuItem>
        <MenuItem icon={<PowerOff className="size-3.5" />} onSelect={() => setPending({ kind: 'power', action: 'power-off' })}>
          Power off…
        </MenuItem>
        <MenuItem icon={<RotateCcw className="size-3.5" />} onSelect={() => setPending({ kind: 'power', action: 'reboot' })}>
          Reboot…
        </MenuItem>
      </Menu>
      <Button size="sm" variant="ghost" className="ml-auto" onClick={onClear} disabled={busy}>
        Clear selection
      </Button>

      {pending?.kind === 'power' && (
        <PowerConfirm
          action={pending.action}
          hosts={selected}
          claimed={claimed.length}
          busy={busy}
          onClose={() => setPending(null)}
          onConfirm={(force) => {
            void actAll(pending.action, force).then(() => setPending(null));
          }}
        />
      )}
      {pending?.kind === 'add-label' && (
        <LabelDialog
          mode="add"
          count={n}
          busy={busy}
          error={labelError}
          suggestions={userLabelKeys}
          onClose={() => setPending(null)}
          onApply={(key, value) => {
            setLabelError(null);
            void patchAll(`Label ${key}=${value}`, { labels: { [key]: value } }, setLabelError).then((ok) => ok && setPending(null));
          }}
        />
      )}
      {pending?.kind === 'remove-label' && (
        <LabelDialog
          mode="remove"
          count={n}
          busy={busy}
          error={labelError}
          suggestions={userLabelKeys}
          onClose={() => setPending(null)}
          onApply={(key) => {
            setLabelError(null);
            void patchAll(`Removed label ${key}`, { labels: { [key]: null } }, setLabelError).then((ok) => ok && setPending(null));
          }}
        />
      )}
    </div>
  );
}

function PowerConfirm({
  action,
  hosts,
  claimed,
  busy,
  onClose,
  onConfirm,
}: {
  action: HostAction;
  hosts: Host[];
  claimed: number;
  busy: boolean;
  onClose: () => void;
  onConfirm: (force: boolean) => void;
}) {
  const [force, setForce] = useState(false);
  const id = useId();
  const shown = hosts.slice(0, 8);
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
      <p>{ACTION_HELP[action]}</p>
      <ul className="max-h-40 overflow-y-auto rounded-md border border-border bg-surface-2/50 px-3 py-2 font-mono text-xs">
        {shown.map((h) => (
          <li key={`${h.namespace}/${h.name}`}>{h.name}</li>
        ))}
        {hosts.length > shown.length && <li className="text-muted">… and {hosts.length - shown.length} more</li>}
      </ul>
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
  busy,
  error,
  suggestions,
  onClose,
  onApply,
}: {
  mode: 'add' | 'remove';
  count: number;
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
