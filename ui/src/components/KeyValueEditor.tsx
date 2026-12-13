// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Plus, X } from 'lucide-react';
import { Button } from './ui/Button';
import { Input } from './ui/form';

export interface KeyValueRow {
  key: string;
  value: string;
}

/** Rows of a label map being edited; problems are by row. */
export function KeyValueEditor({
  rows,
  onChange,
  errors,
  label,
  addLabel = 'Add label',
}: {
  rows: KeyValueRow[];
  onChange: (rows: KeyValueRow[]) => void;
  errors?: (string | null)[];
  /** What the rows are, for screen readers: "Host label". */
  label: string;
  addLabel?: string;
}) {
  const update = (i: number, patch: Partial<KeyValueRow>) =>
    onChange(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  return (
    <div className="space-y-1.5">
      {rows.map((r, i) => (
        <div key={i}>
          <div className="flex items-center gap-2">
            <Input
              size="sm"
              mono
              placeholder="key"
              aria-label={`${label} ${i + 1} key`}
              aria-invalid={errors?.[i] ? true : undefined}
              value={r.key}
              onChange={(e) => update(i, { key: e.target.value })}
            />
            <span className="text-muted" aria-hidden>
              =
            </span>
            <Input
              size="sm"
              mono
              placeholder="value"
              aria-label={`${label} ${i + 1} value`}
              aria-invalid={errors?.[i] ? true : undefined}
              value={r.value}
              onChange={(e) => update(i, { value: e.target.value })}
            />
            <Button
              size="icon-sm"
              variant="ghost"
              aria-label={`Remove ${label.toLowerCase()} ${i + 1}`}
              onClick={() => onChange(rows.filter((_, j) => j !== i))}
              icon={<X className="size-3.5" />}
            />
          </div>
          {errors?.[i] && <p className="mt-0.5 text-xs text-rose-600 dark:text-rose-400">{errors[i]}</p>}
        </div>
      ))}
      <Button size="sm" variant="ghost" icon={<Plus className="size-3.5" />} onClick={() => onChange([...rows, { key: '', value: '' }])}>
        {addLabel}
      </Button>
    </div>
  );
}
