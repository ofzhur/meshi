// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { DiskItem } from '../api/types';
import { formatDiskSize } from '../lib/format';

/** What goes and what stays: the "!" lines are data on a system's own root, the loss that people forget. */
export function GoneAndStays({ gone, stays }: { gone: DiskItem[]; stays: DiskItem[] }) {
  return (
    <div className="grid gap-4 sm:grid-cols-2" data-testid="decision-columns">
      <DiskItems title="Gone" items={gone} testId="decision-gone" />
      <DiskItems title="Stays" items={stays} testId="decision-stays" />
    </div>
  );
}

/** A list of things on disks, each with what is in it. */
export function DiskItems({ title, items, testId }: { title: string; items: DiskItem[]; testId: string }) {
  return (
    <div>
      <h3 className="mb-1 text-[11px] font-semibold tracking-wide text-muted uppercase">{title}</h3>
      <ul className="space-y-1" data-testid={testId}>
        {items.length === 0 && <li className="text-muted">nothing</li>}
        {items.map((it, i) => (
          <li key={i} className="break-words">
            <bdi className="font-mono text-xs">{it.name}</bdi>{' '}
            {it.text && (
              <>
                <bdi>{it.text}</bdi>{' '}
              </>
            )}
            <span className="text-xs text-muted">
              {it.count > 0 ? '' : it.closed ? 'encrypted or locked: cannot tell' : [it.holds, it.used >= 0 ? `${formatDiskSize(it.used)} used` : ''].filter(Boolean).join(', ')}
            </span>
            {it.folders.map((f) => (
              <span key={f} className="block text-xs text-rose-700 dark:text-rose-300" data-testid="decision-folder">
                ! <bdi className="font-mono">{f}</bdi>, with that system
              </span>
            ))}
          </li>
        ))}
      </ul>
    </div>
  );
}
