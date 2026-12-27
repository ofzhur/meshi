// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useEffect, useRef } from 'react';
import type { End } from '../../terminal/protocol';
import { createScreen } from '../../terminal/screen';
import { Shell } from '../../terminal/shell';
import type { Attempt } from './attempt';

export interface TerminalAreaProps {
  attempt: Attempt;
  url: string;
  reach: () => Promise<boolean>;
  onShell: (shell: Shell) => void;
  onPaste: (what: 'too-long' | 'cleaned') => void;
  onEnd: (end: End, opened: boolean, attempt: Attempt) => void;
}

/** The black area. What a server sends is in here, and nowhere else on the page. Each attempt wants a key of its own. */
export function TerminalArea({ attempt, url, ...handlers }: TerminalAreaProps) {
  const el = useRef<HTMLDivElement>(null);
  const latest = useRef(handlers);
  useEffect(() => {
    latest.current = handlers;
  });
  useEffect(() => {
    if (!el.current) return;
    const shell = new Shell(el.current, {
      url,
      request: attempt.request,
      label: `Terminal on ${attempt.target.title}`,
      fontSize: 13,
      createScreen,
      reach: () => latest.current.reach(),
      onPaste: (what) => latest.current.onPaste(what),
      onEnd: (end, opened) => latest.current.onEnd(end, opened, attempt),
    });
    latest.current.onShell(shell);
    return () => shell.dispose();
  }, [attempt, url]);
  return (
    // The text of one that ended can be read with the keys: nothing else shows then that it has them.
    <div className="min-h-0 flex-1 bg-[#0b0d12] py-1 pl-2 ring-accent ring-inset has-[textarea:read-only:focus]:ring-2">
      {/* Clip, not hidden: the library's field for the keys may stand below the edge once this got smaller, and to show it a browser would scroll the text away. */}
      <div ref={el} className="size-full overflow-clip" data-testid="terminal" />
    </div>
  );
}
