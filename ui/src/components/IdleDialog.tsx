// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert } from 'lucide-react';
import { useEffect, useRef, useState } from 'react';
import { errorMessage, isAuthUnavailable, isUnauthorized } from '../api/client';
import type { SessionInfo } from '../api/types';
import { idleSentence, useAuth } from '../auth/auth-context';
import {
  ACTIVITY_EVENTS,
  createIdleWatcher,
  formatCountdown,
  idleDeadline,
  idleLimitMs,
  openSessionChannel,
  type IdleWatcher,
  type SessionChannel,
} from '../auth/idle';
import { Button } from './ui/Button';
import { Dialog } from './ui/Dialog';

/** Keys tell meshi at most this often that somebody is there while the warning shows, for a meshi that cannot take it now. */
const ANSWER_EVERY_MS = 3_000;

/**
 * The idle limit of a sign-in session: posts activity while the person
 * uses the page, and two minutes before the limit asks whether to stay
 * signed in. Tabs share activity through a BroadcastChannel. Nothing for
 * shared tokens without a session, or in auth mode none.
 */
export function IdleDialog(props: IdleDialogProps) {
  const { credential, session } = useAuth();
  const info = credential === 'session' ? (session?.session ?? null) : null;
  if (!info) return null;
  return <IdleWatch key={info.name} session={info} {...props} />;
}

export interface IdleDialogProps {
  /**
   * There is an open terminal: a dialog would take the keys that are meant for
   * it. So none comes, and what the person does stays signed in by itself. The
   * page has to show the warning then, with onWarn.
   */
  quiet?: boolean;
  /** Gets the time at which the session ends while there is a warning, else null. */
  onWarn?: (until: number | null) => void;
}

function IdleWatch({ session, quiet = false, onWarn }: IdleDialogProps & { session: SessionInfo }) {
  const auth = useAuth();
  const latest = useRef(auth);
  useEffect(() => {
    latest.current = auth;
  });
  const used = useRef<() => void>(() => undefined);
  const [limit] = useState(() => idleLimitMs(session));
  const [firstDeadline] = useState(() => idleDeadline(session));
  const watcher = useRef<IdleWatcher | null>(null);
  const [until, setUntil] = useState<number | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let channel: SessionChannel | null = null;
    const w = createIdleWatcher({
      deadline: firstDeadline,
      limit,
      postActivity: () => latest.current.client.sessionActivity(),
      readDeadline: async () => {
        const fresh = await latest.current.refreshSession();
        const d = fresh?.session ? idleDeadline(fresh.session) : Number.NaN;
        if (!Number.isFinite(d)) throw new Error('the API did not say when the session ends');
        return d;
      },
      warn: (u) => {
        setUntil(u);
        setNow(Date.now());
        setError(null);
      },
      expired: () => latest.current.sessionEnded(idleSentence(limit / 60_000)),
      broadcast: (m) => channel?.post(m),
    });
    channel = openSessionChannel((m) => {
      if (m.type === 'activity') w.activityElsewhere(m.at);
    });
    watcher.current = w;
    const onInput = () => used.current();
    for (const ev of ACTIVITY_EVENTS) window.addEventListener(ev, onInput, { capture: true, passive: true });
    const onVisible = () => {
      if (document.visibilityState === 'visible') w.check();
    };
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      w.stop();
      channel?.close();
      watcher.current = null;
      for (const ev of ACTIVITY_EVENTS) window.removeEventListener(ev, onInput, { capture: true });
      document.removeEventListener('visibilitychange', onVisible);
    };
  }, [limit, firstDeadline]);

  // Every answer of GET /api/v1/session says when the session ends.
  const expires = session.idleExpiresAt;
  useEffect(() => {
    watcher.current?.serverDeadline(Date.parse(expires));
  }, [expires]);

  // The countdown.
  useEffect(() => {
    if (until === null) return;
    const t = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(t);
  }, [until]);

  const stay = () => {
    const w = watcher.current;
    if (!w || busy) return;
    setBusy(true);
    setError(null);
    w.stay().then(
      () => setBusy(false),
      (err: unknown) => {
        setBusy(false);
        // A 401 shows the sign-in page by itself.
        if (isUnauthorized(err)) return;
        setError(isAuthUnavailable(err) ? 'meshi cannot check sign-ins right now. Try again in a moment.' : errorMessage(err));
      },
    );
  };

  // While the warning is there and no dialog, a key is the answer to it.
  const answeredAt = useRef(0);
  useEffect(() => {
    used.current = () => {
      if (!quiet || until === null) return watcher.current?.input();
      if (Date.now() - answeredAt.current < ANSWER_EVERY_MS) return;
      answeredAt.current = Date.now();
      stay();
    };
  });
  useEffect(() => {
    onWarn?.(until);
    return () => onWarn?.(null);
  }, [until, onWarn]);

  const minutes = Math.round(limit / 60_000);
  return (
    <Dialog
      open={until !== null && !quiet}
      onClose={stay}
      title="You will be signed out soon"
      size="sm"
      footer={
        <>
          <Button onClick={() => auth.signOut()} disabled={busy}>
            Sign out
          </Button>
          <Button variant="primary" onClick={stay} loading={busy} data-autofocus>
            Stay signed in
          </Button>
        </>
      }
    >
      <div className="space-y-2 text-sm text-fg" data-testid="idle-dialog">
        <p>
          meshi signs you out after {minutes} {minutes === 1 ? 'minute' : 'minutes'} without activity.
        </p>
        <p>
          You will be signed out in{' '}
          <span role="timer" className="font-mono font-semibold tabular-nums">
            {formatCountdown((until ?? now) - now)}
          </span>
          .
        </p>
        {error && (
          <p
            role="alert"
            className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs text-rose-800 dark:bg-rose-500/10 dark:text-rose-300"
          >
            <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            <span className="min-w-0">{error}</span>
          </p>
        )}
      </div>
    </Dialog>
  );
}
