// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The second factor for a terminal. The page asks for it itself, in its own
// field: whoever has a ticket is not asked, and whoever cannot get one reads why
// before they type anything.

import { useCallback, useEffect, useRef, useState, useSyncExternalStore, type RefObject } from 'react';
import { ApiError } from '../../api/client';
import { useAuth } from '../../auth/auth-context';
import { cleanCode, isTotpCode } from '../../auth/codes';
import { codeProblem, RECOVERY_CODE_DOES_NOT_COUNT } from '../../auth/errors';
import { givesNoTicket } from '../../auth/factor';
import { READ_MS, why, within } from './requests';

/** What the proof is for, in the audit log. */
const PURPOSE = 'terminal';

/** How this person proves their second factor now. */
export type ProofWay =
  | { way: 'looking' }
  | { way: 'ticket' }
  | { way: 'code' }
  | { way: 'sign_in' }
  /** They get no ticket, whatever they do; reason is the API's. */
  | { way: 'none'; reason: string; message: string }
  /** meshi did not say it. */
  | { way: 'unknown'; message: string };

export interface Proof {
  now: ProofWay;
  /** Looks for a ticket without asking the person: this tab's, another tab's, that of a sign-in a moment ago. */
  find: () => Promise<string | null>;
  /** meshi refused this ticket. */
  refuse: (ticket: string) => void;
  /** Asks meshi again how this person proves it. */
  again: () => void;
  /** meshi takes no code of this person any more, says its answer to one. */
  over: (answer: ApiError) => void;
}

/** host is the terminal's, as namespace/name. While nothing is wanted of the person, meshi is not asked either. */
export function useProof(host: string, wanted: boolean): Proof {
  const { client, factors } = useAuth();
  const ticket = useSyncExternalStore(factors.subscribe, () => factors.ticket());
  const [asked, setAsked] = useState<ProofWay>({ way: 'looking' });
  const gone = useRef(false);
  useEffect(() => {
    gone.current = false;
    return () => {
      gone.current = true;
    };
  }, []);

  const find = useCallback(async (): Promise<string | null> => {
    if (await factors.look()) return factors.ticket();
    try {
      // Without a code: a ticket right after a sign-in at a provider, else what is missing.
      await within(READ_MS, () => client.proveFactor({ for: PURPOSE, host }));
      return factors.ticket();
    } catch (err) {
      // The page may be closed before meshi answers, or before it is given up.
      if (!gone.current) setAsked(wayOf(err));
      return null;
    }
  }, [client, factors, host]);

  const again = useCallback(() => {
    setAsked({ way: 'looking' });
    void find();
  }, [find]);

  useEffect(() => {
    if (wanted && ticket === null) again();
  }, [wanted, ticket, again]);

  const refuse = useCallback((t: string) => factors.refuse(t), [factors]);
  const over = useCallback((answer: ApiError) => setAsked(wayOf(answer)), []);
  return { now: ticket !== null ? { way: 'ticket' } : asked, find, refuse, again, over };
}

function wayOf(err: unknown): ProofWay {
  if (givesNoTicket(err)) return { way: 'none', reason: err.reason, message: err.message };
  if (err instanceof ApiError) {
    if (err.code === 'second_factor_unavailable') return { way: 'sign_in' };
    // meshi takes a code of this person, and there was none.
    if (err.status === 422) return { way: 'code' };
  }
  return { way: 'unknown', message: why(err, codeProblem) };
}

export interface CodeEntry {
  value: string;
  error: string | null;
  busy: boolean;
  field: RefObject<HTMLInputElement | null>;
  change: (value: string) => void;
  /** Sends the code; true when meshi gave a ticket for it. */
  prove: () => Promise<boolean>;
}

/** The code of the person's app, typed for a terminal on host; over is that of its proof. */
export function useCode(host: string, over: Proof['over']): CodeEntry {
  const { client } = useAuth();
  const [value, setValue] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const field = useRef<HTMLInputElement>(null);
  const refuse = (problem: string) => {
    setError(problem);
    return false;
  };
  // Once the field takes keys again.
  useEffect(() => {
    if (error !== null && !busy) field.current?.focus();
  }, [error, busy]);
  const prove = async () => {
    const code = cleanCode(value);
    if (!isTotpCode(code)) {
      field.current?.focus();
      return refuse(RECOVERY_CODE_DOES_NOT_COUNT);
    }
    setBusy(true);
    setError(null);
    try {
      await within(READ_MS, () => client.proveFactor({ code, for: PURPOSE, host }));
      return true;
    } catch (err) {
      if (!givesNoTicket(err)) return refuse(why(err, codeProblem));
      over(err);
      return false;
    } finally {
      // A code counts once: whatever came of it, this one is over.
      setValue('');
      setBusy(false);
    }
  };
  return { value, error, busy, field, change: setValue, prove };
}
