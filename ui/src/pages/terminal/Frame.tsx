// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useEffect, useRef, type ReactNode } from 'react';
import { Link } from 'react-router';
import type { HostDetail } from '../../api/types';
import { Logo } from '../../components/Logo';
import { Card } from '../../components/ui/misc';
import { cn } from '../../lib/util';
import type { End } from '../../terminal/protocol';
import type { Said } from '../../terminal/said';
import { Ways } from './Ways';

/** The page while there is no terminal on it: what is missing for one, or why there is none. */
export function Frame({ title, link, focus = false, children }: { title: string; link?: string; focus?: boolean; children: ReactNode }) {
  const heading = useRef<HTMLHeadingElement>(null);
  // After a terminal the focus was in it: it goes to what took its place, unless a field has it.
  useEffect(() => {
    if (focus && (document.activeElement === document.body || document.activeElement === null)) heading.current?.focus();
  }, [focus]);
  return (
    <main className="min-h-0 flex-1 overflow-y-auto">
      <div className="mx-auto w-full max-w-xl space-y-4 px-4 py-5 sm:py-10">
        <div className="flex items-center gap-3">
          <Logo />
          <div className="min-w-0">
            <h1 ref={heading} tabIndex={-1} className="text-lg font-semibold tracking-tight break-words outline-none">
              Terminal on {title}
            </h1>
            {link && (
              <Link to={link} className="text-xs font-medium text-accent-text hover:underline">
                Go to the host
              </Link>
            )}
          </div>
        </div>
        <Card className="p-4 sm:p-5">{children}</Card>
      </div>
    </main>
  );
}

/** Two host keys to compare, whole. */
function Keys({ end }: { end: End }) {
  if (!end.hostKey) return null;
  return (
    <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-xs" data-testid="host-keys">
      <dt className="text-muted">It shows</dt>
      <dd className="font-mono break-all">{end.hostKey}</dd>
      <dt className="text-muted">meshi knows</dt>
      <dd className="font-mono break-all">{end.knownHostKey}</dd>
    </dl>
  );
}

/** Why there is no terminal, or none any more, and what helps. */
export function Because({
  said,
  end,
  host,
  againLabel,
  busy,
  problem,
  onAgain,
  onLoginClosed,
  className,
}: {
  said: Said;
  end: End;
  host: HostDetail;
  againLabel: string;
  /** It is being tried again. */
  busy: boolean;
  /** Why it could not be tried again. */
  problem: string | null;
  onAgain: () => void;
  onLoginClosed: () => void;
  className?: string;
}) {
  return (
    <div className={cn('space-y-3 text-sm', className)}>
      <p className="break-words">
        <strong className="font-semibold">{said.what}</strong> {said.more}
      </p>
      <Keys end={end} />
      <Ways ways={said.ways} host={host} againLabel={againLabel} busy={busy} onAgain={onAgain} onLoginClosed={onLoginClosed} />
      <p role="status" className="sr-only">
        {busy && 'Reading the host…'}
      </p>
      {problem && (
        <p role="alert" className="text-rose-700 dark:text-rose-300">
          {problem}
        </p>
      )}
    </div>
  );
}

/** Below the text of a terminal that ended. It takes the focus: the keys are the page's again. */
export function EndNotice({ children }: { children: ReactNode }) {
  const ref = useRef<HTMLElement>(null);
  useEffect(() => ref.current?.focus(), []);
  return (
    <section
      ref={ref}
      tabIndex={-1}
      aria-label="The end of the terminal"
      className="max-h-[45%] shrink-0 overflow-y-auto border-t border-border bg-surface px-3 py-3 outline-none"
      data-testid="terminal-end"
    >
      {children}
    </section>
  );
}
