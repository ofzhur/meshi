// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useId } from 'react';
import { RESET_HELP, RESET_LABEL, type ResetAsk } from '../lib/shutdown';
import { Checkbox } from './ui/form';

/**
 * The permission to reset a server that does not shut down, or whose shutdown
 * nobody could follow. A selection says it in words of its own (label, help), and
 * goes on without the servers that it is needed for.
 */
export function ResetBox({
  ask,
  checked,
  onChange,
  label = RESET_LABEL[ask],
  help = RESET_HELP[ask],
  required = ask === 'must',
}: {
  ask: Exclude<ResetAsk, 'none'>;
  checked: boolean;
  onChange: (checked: boolean) => void;
  label?: string;
  help?: string;
  required?: boolean;
}) {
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
        required={required}
        onChange={(e) => onChange(e.target.checked)}
        aria-describedby={`${id}-help`}
        className="mt-0.5 shrink-0"
      />
      <div className="space-y-1">
        <label htmlFor={id} className="block font-medium">
          {label}
        </label>
        <p id={`${id}-help`}>{help}</p>
      </div>
    </div>
  );
}
