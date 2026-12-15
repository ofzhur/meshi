// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useState, type ReactNode } from 'react';
import type { HostDetail } from '../../api/types';
import { RelativeTime } from '../../components/RelativeTime';
import { Button } from '../../components/ui/Button';
import { Panel } from '../../components/ui/misc';
import { describeEntry } from '../../lib/archive';
import { cn } from '../../lib/util';

/** How many entries the panel shows before "Show all". */
const SHOWN = 10;

/** The host's life, newest first: what meshi's controllers recorded. */
export function HistoryPanel({ host }: { host: HostDetail }) {
  const [all, setAll] = useState(false);
  const entries = [...host.history].reverse();
  const shown = all ? entries : entries.slice(0, SHOWN);
  let body: ReactNode;
  if (entries.length === 0) {
    body = <p className="text-sm text-muted">No history yet.</p>;
  } else {
    body = (
      <>
        <ol className="space-y-2" aria-label="History, newest first">
          {shown.map((e, i) => {
            const d = describeEntry(e);
            return (
              <li key={`${e.time ?? ''}-${i}`} className="text-sm" data-testid="history-entry" data-type={e.type}>
                <div className="flex flex-wrap items-baseline justify-between gap-x-3">
                  <span className={cn(d.failed && 'text-rose-700 dark:text-rose-300')}>{d.text}</span>
                  <RelativeTime time={e.time} className="text-xs text-muted" />
                </div>
                {d.detail && <p className="text-xs break-words text-muted">{d.detail}</p>}
              </li>
            );
          })}
        </ol>
        {entries.length > SHOWN && (
          <Button size="sm" variant="ghost" className="mt-2" onClick={() => setAll(!all)}>
            {all ? 'Show the latest' : `Show all ${entries.length}`}
          </Button>
        )}
      </>
    );
  }
  return (
    <Panel title="History" data-testid="history-panel">
      {body}
    </Panel>
  );
}
