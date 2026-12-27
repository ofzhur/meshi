// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { TriangleAlert, X } from 'lucide-react';
import { useState } from 'react';
import { Button } from '../../components/ui/Button';
import { cn } from '../../lib/util';
import type { Line } from './lines';

/** What the form would have said of the server, for whoever got the shell without one. */
export function Notes({ lines }: { lines: Line[] }) {
  const [hidden, setHidden] = useState(false);
  if (hidden) return null;
  return (
    <div className="flex shrink-0 items-start gap-2 border-b border-border bg-surface-2 px-3 py-1.5 text-xs" data-testid="terminal-notes">
      <ul className="min-w-0 flex-1 space-y-1">
        {lines.map((l) => (
          <li key={l.key} className={cn('flex items-start gap-1.5 break-words', !l.weighs && 'text-muted')} data-testid={`line-${l.key}`}>
            {l.weighs && <TriangleAlert className="mt-0.5 size-3.5 shrink-0 text-amber-600 dark:text-amber-400" aria-hidden />}
            <span className="min-w-0">{l.text}</span>
          </li>
        ))}
      </ul>
      <Button variant="ghost" size="icon-sm" aria-label="Hide" onClick={() => setHidden(true)} icon={<X className="size-3.5" />} />
    </div>
  );
}
