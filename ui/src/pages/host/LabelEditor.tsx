// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Lock, Plus, Undo2, X } from 'lucide-react';
import { useId, useMemo, useState } from 'react';
import { Button } from '../../components/ui/Button';
import { Input } from '../../components/ui/form';
import { Panel } from '../../components/ui/misc';
import { labelPatch, shortSystemKey, splitLabels, validateLabelKey, validateLabelValue } from '../../lib/labels';
import { cn } from '../../lib/util';

interface Row {
  key: string;
  value: string;
  /** The value the host has; undefined for a label added here. */
  original?: string;
  removed: boolean;
}

function rowsOf(labels: Record<string, string>): Row[] {
  return splitLabels(labels).user.map(([key, value]) => ({ key, value, original: value, removed: false }));
}

/** Whether the user changed a row: its value, removed it or added it. */
function edited(r: Row): boolean {
  return r.removed || r.original === undefined || r.value !== r.original;
}

/**
 * The rows of new labels with the user's edits kept: an untouched row
 * follows the labels (changed, gone or new), an edited one stays as the
 * user left it.
 */
function rebase(rows: Row[], labels: Record<string, string>): Row[] {
  const edits = new Map(rows.filter(edited).map((r) => [r.key, r]));
  const fresh = rowsOf(labels);
  const out = fresh.map((r) => {
    const e = edits.get(r.key);
    edits.delete(r.key);
    // An edit the labels caught up with is no edit any more.
    if (!e || (!e.removed && e.value.trim() === r.value)) return r;
    return e;
  });
  for (const e of edits.values()) {
    // Removed here and gone there: nothing left to do. Changed here and
    // gone there: the user's value is new now.
    if (!e.removed) out.push({ ...e, original: undefined });
  }
  return out;
}

/**
 * The host's labels: meshi's own read-only, the operators' editable. Saving
 * sends a merge patch of the user's edits only, against the values the
 * rows started from: changed and added keys with their values, removed
 * ones with null. Labels changed elsewhere meanwhile show up in the rows
 * the user did not touch and are never sent back.
 */
export function LabelEditor({
  labels,
  readOnly,
  saving,
  onSave,
}: {
  labels: Record<string, string>;
  readOnly: boolean;
  saving: boolean;
  /** Sends the patch; resolves with the host's labels after it. */
  onSave: (patch: Record<string, string | null>) => Promise<{ labels: Record<string, string> }>;
}) {
  const id = useId();
  const base = JSON.stringify(labels);
  const [rows, setRows] = useState<Row[]>(() => rowsOf(labels));
  const [seen, setSeen] = useState(base);
  const [newKey, setNewKey] = useState('');
  const [newValue, setNewValue] = useState('');
  const [addError, setAddError] = useState<string | null>(null);
  const [saveError, setSaveError] = useState<string | null>(null);

  const patch = useMemo(() => {
    const before = Object.fromEntries(rows.flatMap((r) => (r.original === undefined ? [] : [[r.key, r.original]])));
    const draft = Object.fromEntries(rows.filter((r) => !r.removed).map((r) => [r.key, r.value.trim()]));
    return labelPatch(before, draft);
  }, [rows]);
  const changes = Object.keys(patch).length;
  const valueErrors = rows.map((r) => (r.removed ? null : validateLabelValue(r.value.trim())));
  const invalid = valueErrors.some(Boolean);

  // The host changed (a save, an event): follow its labels, keeping what
  // the user is in the middle of editing.
  if (base !== seen) {
    setSeen(base);
    setRows(rebase(rows, labels));
  }

  const { system } = splitLabels(labels);

  const add = () => {
    const key = newKey.trim();
    const value = newValue.trim();
    const problem =
      validateLabelKey(key) ??
      validateLabelValue(value) ??
      (rows.some((r) => r.key === key && !r.removed) ? `${key} is set already; change its value above` : null);
    if (problem) {
      setAddError(problem);
      return;
    }
    setRows((cur) => {
      const existing = cur.findIndex((r) => r.key === key);
      if (existing >= 0) return cur.map((r, i) => (i === existing ? { ...r, value, removed: false } : r));
      return [...cur, { key, value, removed: false }];
    });
    setNewKey('');
    setNewValue('');
    setAddError(null);
  };

  const save = async () => {
    setSaveError(null);
    try {
      const saved = await onSave(patch);
      setRows(rowsOf(saved.labels));
    } catch (err) {
      setSaveError(err instanceof Error ? err.message : String(err));
    }
  };

  return (
    <Panel
      title="Labels"
      data-testid="labels-panel"
      actions={
        !readOnly &&
        changes > 0 && (
          <>
            <span className="text-xs text-muted">{changes === 1 ? '1 change' : `${changes} changes`}</span>
            <Button size="sm" variant="ghost" onClick={() => setRows(rowsOf(labels))} disabled={saving}>
              Discard
            </Button>
            <Button size="sm" variant="primary" onClick={() => void save()} loading={saving} disabled={invalid}>
              Save labels
            </Button>
          </>
        )
      }
    >
      <ul className="space-y-1" aria-label="System labels">
        {system.map(([k, v]) => (
          <li key={k} className="flex items-center gap-2 text-xs" title="Set by meshi; read-only">
            <Lock className="size-3 shrink-0 text-subtle" aria-label="read-only" />
            <span className="w-24 shrink-0 truncate font-mono text-subtle" title={k}>
              {shortSystemKey(k)}
            </span>
            <span className="truncate font-mono text-muted">{v}</span>
          </li>
        ))}
      </ul>
      <div className="my-3 h-px bg-border" />
      {rows.length === 0 && <p className="text-xs text-muted">No labels of your own yet.</p>}
      <ul className="space-y-1.5" aria-label="Your labels">
        {rows.map((r, i) => (
          <li key={r.key} className="flex items-center gap-2">
            <span
              className={cn(
                'min-w-0 flex-1 truncate font-mono text-xs',
                r.removed && 'text-muted line-through',
                r.original === undefined && 'text-emerald-700 dark:text-emerald-400',
              )}
              title={r.key}
            >
              {r.key}
            </span>
            {readOnly ? (
              <span className="min-w-0 flex-1 truncate font-mono text-xs">{r.value}</span>
            ) : (
              <>
                <Input
                  size="sm"
                  mono
                  className="min-w-0 flex-1"
                  aria-label={`Value of label ${r.key}`}
                  aria-invalid={valueErrors[i] ? true : undefined}
                  title={valueErrors[i] ?? undefined}
                  disabled={r.removed}
                  value={r.value}
                  onChange={(e) =>
                    setRows((cur) => cur.map((x, j) => (j === i ? { ...x, value: e.target.value } : x)))
                  }
                />
                {r.removed ? (
                  <Button
                    size="icon-sm"
                    variant="ghost"
                    aria-label={`Keep label ${r.key}`}
                    onClick={() => setRows((cur) => cur.map((x, j) => (j === i ? { ...x, removed: false } : x)))}
                    icon={<Undo2 className="size-3.5" />}
                  />
                ) : (
                  <Button
                    size="icon-sm"
                    variant="ghost"
                    aria-label={`Remove label ${r.key}`}
                    onClick={() =>
                      setRows((cur) =>
                        r.original === undefined
                          ? cur.filter((_, j) => j !== i)
                          : cur.map((x, j) => (j === i ? { ...x, removed: true } : x)),
                      )
                    }
                    icon={<X className="size-3.5" />}
                  />
                )}
              </>
            )}
          </li>
        ))}
      </ul>
      {!readOnly && (
        <form
          noValidate
          className="mt-3 flex items-start gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            add();
          }}
        >
          <Input
            size="sm"
            mono
            className="min-w-0 flex-1"
            placeholder="key"
            aria-label="New label key"
            aria-invalid={addError ? true : undefined}
            aria-describedby={addError ? `${id}-add-error` : undefined}
            value={newKey}
            onChange={(e) => setNewKey(e.target.value)}
          />
          <Input
            size="sm"
            mono
            className="min-w-0 flex-1"
            placeholder="value"
            aria-label="New label value"
            value={newValue}
            onChange={(e) => setNewValue(e.target.value)}
          />
          <Button size="sm" type="submit" icon={<Plus className="size-3.5" />} aria-label="Add label">
            Add
          </Button>
        </form>
      )}
      {addError && (
        <p id={`${id}-add-error`} role="alert" className="mt-1 text-xs text-rose-600 dark:text-rose-400">
          {addError}
        </p>
      )}
      {saveError && (
        <p role="alert" className="mt-2 text-xs text-rose-600 dark:text-rose-400">
          {saveError}
        </p>
      )}
    </Panel>
  );
}
