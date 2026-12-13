// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useSyncExternalStore } from 'react';
import { loadLocal, saveLocal } from './util';

export type ThemePreference = 'system' | 'light' | 'dark';

const KEY = 'meshi.theme';
const listeners = new Set<() => void>();
let preference: ThemePreference = 'system';

function systemDark(): boolean {
  return typeof window.matchMedia === 'function' && window.matchMedia('(prefers-color-scheme: dark)').matches;
}

/** Sets the dark class on <html> from the preference and the system's. */
function apply() {
  const dark = preference === 'dark' || (preference === 'system' && systemDark());
  document.documentElement.classList.toggle('dark', dark);
}

/** Reads the stored preference and follows the system's changes. Call once at start. */
export function initTheme(): void {
  const stored = loadLocal<string>(KEY, 'system');
  preference = stored === 'light' || stored === 'dark' ? stored : 'system';
  apply();
  if (typeof window.matchMedia === 'function') {
    window.matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => {
      apply();
      listeners.forEach((l) => l());
    });
  }
}

export function setThemePreference(p: ThemePreference): void {
  preference = p;
  saveLocal(KEY, p);
  apply();
  listeners.forEach((l) => l());
}

/** The next preference of the toggle: system -> light -> dark -> system. */
export function nextTheme(p: ThemePreference): ThemePreference {
  return p === 'system' ? 'light' : p === 'light' ? 'dark' : 'system';
}

export function useThemePreference(): ThemePreference {
  return useSyncExternalStore(
    (cb) => {
      listeners.add(cb);
      return () => listeners.delete(cb);
    },
    () => preference,
  );
}
