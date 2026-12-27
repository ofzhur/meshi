// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { TriangleAlert } from 'lucide-react';
import { useEffect, useState } from 'react';
import { Link } from 'react-router';
import { formatCountdown } from '../../auth/idle';
import { Logo } from '../../components/Logo';
import { Button } from '../../components/ui/Button';
import { Spinner } from '../../components/ui/Spinner';
import { cn } from '../../lib/util';
import type { ShellState } from '../../terminal/shell';
import { clockText, moreLabel, type Target } from './lines';
import { WARNS } from './styles';

/**
 * The bar over the terminal. It says which server and which user this is as long
 * as there is a terminal: what stands in the black area a server can write too.
 * low leaves out what a phone with its keyboard open has no place for.
 */
export function Bar({
  target,
  host,
  state,
  low,
  canExtend,
  capped,
  onEnd,
  onExtend,
}: {
  target: Target;
  /** The host's page: it opens beside an open terminal, and does not end it. */
  host: string;
  state: ShellState | null;
  low: boolean;
  canExtend: boolean;
  /** Its end is the session's: more time is not to be had. */
  capped: boolean;
  onEnd: () => void;
  onExtend: () => void;
}) {
  const open = state?.at === 'open';
  const over = state?.at === 'ended' && state.opened;
  return (
    <header className={cn('shrink-0 border-b border-border bg-surface px-3', low ? 'py-1' : 'py-2')}>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        {!low && <Logo size={32} className="max-sm:hidden" />}
        {/* Never cut short: servers often differ in the end of their names only. */}
        <div className={cn('flex min-w-0 flex-1 flex-wrap items-baseline gap-x-3', !low && !over && 'max-sm:basis-full')}>
          <h1 className="max-w-full text-sm font-semibold break-words">
            <Link to={host} target={over ? undefined : '_blank'} className="hover:underline">
              {target.title}
            </Link>
          </h1>
          <p className="min-w-0 text-xs break-words" data-testid="terminal-target">
            <bdi className="font-mono">
              {target.user}@{target.address}
            </bdi>
            <span className="text-muted">, port {target.port}</span>
          </p>
        </div>
        {open && !low && (
          <p className="text-xs text-muted max-sm:flex-1" data-testid="terminal-ends">
            {capped ? 'ends with your session at ' : 'ends at '}
            <time dateTime={new Date(state.endsAt).toISOString()}>{clockText(state.endsAt)}</time>
          </p>
        )}
        {open && canExtend && !capped && !low && (
          <Button size="sm" onClick={onExtend} loading={state.extending}>
            {moreLabel(state.lasts)}
          </Button>
        )}
        {!open && !over && (
          <p className={cn('flex items-center gap-2 text-xs text-muted', !low && 'max-sm:flex-1')}>
            <Spinner className="size-3.5" /> Logging in…
          </p>
        )}
        {!over && (
          <Button size="sm" onClick={onEnd}>
            {open ? 'End' : 'Cancel'}
          </Button>
        )}
        {over && <p className="text-xs font-medium text-muted">ended</p>}
      </div>
      {open && !low && (
        <p className="mt-0.5 text-xs text-muted max-sm:hidden">
          Long work belongs in <code className="font-mono">tmux</code>: a shell ends with its terminal.
        </p>
      )}
    </header>
  );
}

/** The minutes and seconds until a time, each second anew. */
function Countdown({ until }: { until: number }) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, []);
  return (
    <span role="timer" className="font-mono font-semibold tabular-nums">
      {formatCountdown(until - now)}
    </span>
  );
}

/** What is about to happen to an open terminal, or keeps it from meshi: below the bar, over the black area. */
export function Warnings({
  state,
  signOut,
  refused,
  canExtend,
  capped,
  onExtend,
}: {
  state: ShellState;
  /** When the person is signed out without a key, while the page warns of it; else null. */
  signOut: number | null;
  /** Why there was no more time for this terminal. */
  refused: string | null;
  canExtend: boolean;
  capped: boolean;
  onExtend: () => void;
}) {
  const box = cn('flex shrink-0 items-center gap-2 px-3 py-1.5 text-xs', WARNS);
  return (
    <>
      {state.unreachable && (
        <p className={box} data-testid="terminal-unreachable">
          <TriangleAlert className="size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0">meshi does not answer now. What you typed last may not have arrived. Look at your network.</span>
        </p>
      )}
      {refused && (
        <p className={box} data-testid="terminal-not-extended">
          <TriangleAlert className="size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0">{refused}</span>
        </p>
      )}
      {(state.warning === 'idle' || signOut !== null) && (
        <p className={box} data-testid="terminal-warning">
          <TriangleAlert className="size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0">
            Nobody has pressed a key for a while: this terminal ends in <Countdown until={Math.min(state.idleAt, signOut ?? Infinity)} />
            {signOut === null ? '. Any key keeps it.' : ', and you are signed out. Any key keeps both.'}
          </span>
        </p>
      )}
      {state.warning === 'end' && (
        <div className={box} data-testid="terminal-end-warning">
          <TriangleAlert className="size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0">
            This terminal ends in <Countdown until={state.endsAt} />
            {capped ? ', with your session. Sign in again after that.' : canExtend ? '.' : '. After that, Open again begins another one.'}
          </span>
          {canExtend && !capped && (
            <Button size="sm" onClick={onExtend} loading={state.extending}>
              {moreLabel(state.lasts)}
            </Button>
          )}
        </div>
      )}
    </>
  );
}
