// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

/** Joins class names, skipping falsy ones. */
export function cn(...classes: (string | false | null | undefined | 0)[]): string {
  return classes.filter(Boolean).join(' ');
}

/** Reads JSON from localStorage; the fallback when absent or unreadable. */
export function loadLocal<T>(key: string, fallback: T): T {
  try {
    const raw = window.localStorage.getItem(key);
    return raw === null ? fallback : (JSON.parse(raw) as T);
  } catch {
    return fallback;
  }
}

/** Writes JSON to localStorage; quietly does nothing when it cannot. */
export function saveLocal(key: string, value: unknown): void {
  try {
    window.localStorage.setItem(key, JSON.stringify(value));
  } catch {
    // Private mode or a full quota: the setting lasts for the session only.
  }
}

/** Copies text to the clipboard, also where navigator.clipboard is missing (plain HTTP). */
export async function copyText(text: string): Promise<void> {
  if (navigator.clipboard && window.isSecureContext) {
    await navigator.clipboard.writeText(text);
    return;
  }
  const ta = document.createElement('textarea');
  ta.value = text;
  ta.setAttribute('readonly', '');
  ta.style.position = 'fixed';
  ta.style.opacity = '0';
  const before = document.activeElement;
  // Behind an open dialog nothing can be selected: it goes into the dialog, or
  // the browser copies nothing and says it did.
  ([...document.querySelectorAll('dialog[open]')].at(-1) ?? document.body).appendChild(ta);
  ta.select();
  try {
    if (!document.execCommand('copy')) throw new Error('the browser refused to copy');
  } finally {
    ta.remove();
    if (before instanceof HTMLElement) before.focus();
  }
}

/** Whether the whole height of an element is on the screen: neither scrolled away in its dialog nor under a phone's keyboard. */
export function inSight(el: Element): boolean {
  const { top, bottom } = el.getBoundingClientRect();
  const dialog = el.closest('dialog')?.getBoundingClientRect();
  const screen = window.visualViewport ?? { offsetTop: 0, height: window.innerHeight };
  // A pixel less is still the whole of it: heights are fractions.
  return (
    top >= Math.max(dialog?.top ?? 0, screen.offsetTop) - 1 &&
    bottom <= Math.min(dialog?.bottom ?? Infinity, screen.offsetTop + screen.height) + 1
  );
}

/** The key of a host or account in maps and selections. */
export function objectKey(o: { namespace: string; name: string }): string {
  return `${o.namespace}/${o.name}`;
}

/** Lets at most `limit` of the tasks that it is given run at once: the others wait, in their order. */
export function limiter(limit: number): <R>(task: () => Promise<R>) => Promise<R> {
  let free = limit;
  const waiting: (() => void)[] = [];
  return async (task) => {
    if (free > 0) free--;
    else await new Promise<void>((begin) => waiting.push(begin));
    try {
      return await task();
    } finally {
      const next = waiting.shift();
      if (next) next();
      else free++;
    }
  };
}

/** Runs tasks with at most `limit` at once; settles all. */
export async function settleAll<T, R>(
  items: T[],
  fn: (item: T) => Promise<R>,
  limit = 6,
): Promise<PromiseSettledResult<R>[]> {
  const results: PromiseSettledResult<R>[] = new Array<PromiseSettledResult<R>>(items.length);
  let next = 0;
  async function worker() {
    while (next < items.length) {
      const i = next++;
      try {
        results[i] = { status: 'fulfilled', value: await fn(items[i] as T) };
      } catch (reason) {
        results[i] = { status: 'rejected', reason };
      }
    }
  }
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, () => worker()));
  return results;
}
