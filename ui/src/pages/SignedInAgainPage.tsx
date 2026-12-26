// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useEffect, useState, type ReactNode } from 'react';
import { Link, useSearchParams } from 'react-router';
import { ApiError, errorMessage } from '../api/client';
import { useAuth } from '../auth/auth-context';
import { givesNoTicket } from '../auth/factor';
import { principalName } from '../auth/principal';
import { Mascot, type Mood } from '../components/Mascot';
import { Spinner } from '../components/ui/Spinner';

const LINK = 'text-sm font-medium text-accent-text hover:underline';

/**
 * Where a person comes back to who signed in again at their identity provider
 * for a change in another tab: it fetches the ticket, which the other tab gets
 * from this one, and says what to do now.
 */
export function SignedInAgainPage() {
  const { client, session, factors } = useAuth();
  const [params] = useSearchParams();
  const what = params.get('for') ?? 'sign-in';
  const name = session?.session?.name ?? '';
  const [state, setState] = useState<{ done: boolean; problem: ApiError | null }>({ done: false, problem: null });

  useEffect(() => {
    if (!name) return;
    let gone = false;
    void factors.afterSignIn(client, name, what).then((err) => {
      if (!gone) setState({ done: true, problem: err });
    });
    return () => {
      gone = true;
    };
  }, [client, factors, name, what]);

  if (name && !state.done) {
    return (
      <Page mood="operating">
        <p role="status" className="flex items-center gap-2 text-sm text-muted">
          <Spinner /> One moment…
        </p>
      </Page>
    );
  }
  const without = givesNoTicket(state.problem) ? state.problem.message : null;
  if (!name || (state.problem && !without)) {
    return (
      <Page mood="error">
        <h1 className="text-base font-semibold">The other tab cannot go on</h1>
        <p role="alert" className="max-w-md text-sm text-muted">
          {state.problem ? problemOf(state.problem) : 'This page belongs to a sign-in at an identity provider, and there was none.'}
        </p>
        <Link to="/" className={LINK}>
          Go to the hosts
        </Link>
      </Page>
    );
  }
  return (
    <Page mood="inspecting">
      <h1 className="text-base font-semibold">You are signed in again{session ? ` as ${principalName(session.principal)}` : ''}</h1>
      <p role="status" className="max-w-md text-sm text-muted">
        {without && `${without} `}
        Go back to the other tab: it goes on by itself{without ? ', and says so if meshi does not allow it without a second factor' : ''}.
        If you were signed in there as somebody else, it says that and changes nothing. You can close this one.
      </p>
      <Link to="/" className={LINK}>
        Go to the hosts in this tab
      </Link>
    </Page>
  );
}

function problemOf(err: unknown): string {
  if (err instanceof ApiError && err.status === 404) return 'The meshi that answered cannot do this yet: an update is under way. Try again in a minute.';
  return errorMessage(err);
}

function Page({ mood, children }: { mood: Mood; children: ReactNode }) {
  return (
    <main className="flex min-h-screen flex-col items-center justify-center gap-3 px-6 text-center">
      <Mascot mood={mood} />
      {children}
    </main>
  );
}
