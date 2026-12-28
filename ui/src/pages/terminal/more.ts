// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useCallback, useEffect, useRef, useState } from 'react';
import { useAuth } from '../../auth/auth-context';
import type { Shell, ShellState } from '../../terminal/shell';
import type { Proof } from './proof';

/** How far the end of a terminal and that of its session may be apart and still be one: meshi cuts off the fraction of a second. */
const SAME_END_MS = 2000;

/** Another sign-in ends the session, and all its terminals with it. */
const NEEDS_SIGN_IN =
  'More time takes another sign-in, and that ends this terminal. Finish here, or go on in tmux; then sign in again and open another one.';

export interface MoreTime {
  /** The button is there. */
  can: boolean;
  /** The end is the session's: nothing moves it. */
  capped: boolean;
  /** Why there was no more time; null while nobody said so. */
  refused: string | null;
  /** A code is asked for. */
  asking: boolean;
  ask: () => void;
  close: () => void;
  give: () => void;
}

/** What came of the questions for more time. */
interface Asked {
  asking: boolean;
  /** meshi's word on it, and whether another try is of no use. */
  refused: string | null;
  final: boolean;
}

const NOTHING: Asked = { asking: false, refused: null, final: false };

/**
 * More time for an open terminal: with the ticket the page has, or with a code.
 * A person of a provider who has none has to sign in again, which ends the
 * session and so the terminal: for them there is Open again. What came of it is
 * for this terminal: the next one begins anew.
 */
export function useMoreTime(shell: Shell | null, state: ShellState | null, proof: Proof): MoreTime {
  const { session, factors } = useAuth();
  const [all, setAll] = useState<Asked & { shell: Shell | null }>({ ...NOTHING, shell: null });
  const { asking, refused, final } = all.shell === shell ? all : NOTHING;
  const now = useRef(shell);
  useEffect(() => {
    now.current = shell;
  }, [shell]);
  const set = useCallback(
    (change: Partial<Asked>) => {
      // An answer that comes after the terminal is of no use to the next one.
      if (now.current === shell) setAll((was) => ({ ...(was.shell === shell ? was : NOTHING), ...change, shell }));
    },
    [shell],
  );
  const sent = useRef<string | null>(null);

  const give = useCallback(() => {
    const ticket = factors.ticket();
    if (ticket === null || !shell) return;
    set({ asking: false });
    sent.current = ticket;
    shell.extend(ticket);
    shell.focus();
  }, [factors, shell, set]);
  const ask = useCallback(() => {
    set({ refused: null });
    void factors.look().then((has) => (has ? give() : set({ asking: true })));
  }, [factors, give, set]);

  const no = state?.notExtended ?? null;
  useEffect(() => {
    if (!no) return;
    // Without a word on the second factor meshi could not look now: the ticket is as good as before.
    if (no.factor === '') {
      set({ refused: [no.message || 'meshi could not give this terminal more time now.', 'Try again in a moment.'].join(' ') });
      return;
    }
    if (sent.current !== null) factors.refuse(sent.current);
    if (no.factor === 'code') return ask();
    set({
      refused: [no.message || 'meshi gives this terminal no more time.', no.factor === 'sign_in' && NEEDS_SIGN_IN].filter(Boolean).join(' '),
      final: true,
    });
  }, [no, factors, ask, set]);

  return {
    can: !final && !['sign_in', 'none'].includes(proof.now.way),
    capped: Math.abs(Date.parse(session?.session?.expiresAt ?? '') - (state?.endsAt ?? 0)) < SAME_END_MS,
    refused,
    asking: asking && state?.at === 'open',
    ask,
    close: () => {
      set({ asking: false });
      shell?.focus();
    },
    give,
  };
}
