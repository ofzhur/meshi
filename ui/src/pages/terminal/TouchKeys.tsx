// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { MouseEvent, PointerEvent } from 'react';
import { cn } from '../../lib/util';
import type { TouchKey } from '../../terminal/screen';
import type { Shell } from '../../terminal/shell';

const KEYS: { key: TouchKey; label: string; name: string }[] = [
  { key: 'esc', label: 'Esc', name: 'Escape' },
  { key: 'tab', label: 'Tab', name: 'Tab' },
  { key: 'up', label: '↑', name: 'Arrow up' },
  { key: 'down', label: '↓', name: 'Arrow down' },
];

const KEY = 'h-9 min-w-12 flex-1 cursor-pointer rounded-md border px-2 text-sm font-medium select-none';
const PLAIN = 'border-border-strong bg-surface active:bg-surface-2';

/** What a button must not do here: take the focus, which closes a phone's keyboard. */
const keepFocus = (e: MouseEvent | PointerEvent) => e.preventDefault();

/** The keys that a phone's keyboard does not have. */
export function TouchKeys({ shell, ctrl }: { shell: Shell; ctrl: boolean }) {
  return (
    <div
      role="group"
      aria-label="Keys"
      className="hidden shrink-0 gap-1.5 border-t border-border bg-surface px-2 py-1.5 pointer-coarse:flex"
      data-testid="terminal-keys"
      onPointerDown={keepFocus}
      onMouseDown={keepFocus}
    >
      <button
        type="button"
        aria-pressed={ctrl}
        title="Ctrl, for the next key"
        className={cn(KEY, ctrl ? 'border-accent bg-accent-soft text-accent-text' : PLAIN)}
        onClick={() => shell.ctrl(!ctrl)}
      >
        Ctrl
      </button>
      {KEYS.map((k) => (
        <button key={k.key} type="button" aria-label={k.name} className={cn(KEY, PLAIN)} onClick={() => shell.press(k.key)}>
          {k.label}
        </button>
      ))}
    </div>
  );
}
