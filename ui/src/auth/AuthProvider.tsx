// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useQuery, useQueryClient } from '@tanstack/react-query';
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { ApiClient, errorMessage, isUnauthorized } from '../api/client';
import { qk } from '../api/keys';
import type { Info } from '../api/types';
import { Mascot } from '../components/Mascot';
import { Button } from '../components/ui/Button';
import { Spinner } from '../components/ui/Spinner';
import { AuthContext, storedToken, storeToken, type AuthValue } from './auth-context';
import { LoginPage } from './LoginPage';

const SESSION_ENDED = 'The API did not accept the token any more. Sign in again.';

/**
 * Holds the token and the API's info. Without a usable token it shows the
 * login page; a 401 from any request comes back here.
 */
export function AuthProvider({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient();
  const [token, setToken] = useState<string | null>(storedToken);
  const [notice, setNotice] = useState<string | null>(null);
  const tokenRef = useRef(token);
  useEffect(() => {
    tokenRef.current = token;
  }, [token]);

  const signOut = useCallback(
    (reason?: string) => {
      storeToken(null);
      tokenRef.current = null;
      setToken(null);
      setNotice(reason ?? null);
      queryClient.clear();
    },
    [queryClient],
  );

  const sessionEnded = useCallback(() => {
    // Only the token in use ends the session, not a stale request's.
    if (token !== null && tokenRef.current === token) signOut(SESSION_ENDED);
  }, [token, signOut]);

  const client = useMemo(() => new ApiClient({ token, onUnauthorized: sessionEnded }), [token, sessionEnded]);

  // Without a token this probes whether the API needs one (--auth-mode none).
  const infoQuery = useQuery({
    queryKey: [...qk.infoAll, token],
    queryFn: ({ signal }) => client.info(signal),
    staleTime: 5 * 60_000,
    // One quick retry: the page says so when the API is away.
    retry: (count, err) => !isUnauthorized(err) && count < 1,
    retryDelay: 500,
  });

  const signIn = useCallback(
    (newToken: string, info: Info) => {
      storeToken(newToken);
      tokenRef.current = newToken;
      queryClient.setQueryData([...qk.infoAll, newToken], info);
      setNotice(null);
      setToken(newToken);
    },
    [queryClient],
  );

  const value = useMemo<AuthValue | null>(
    () =>
      infoQuery.data
        ? {
            client,
            info: infoQuery.data,
            token,
            readOnly: infoQuery.data.readOnly || infoQuery.data.role !== 'admin',
            signOut: () => signOut(),
            sessionEnded,
          }
        : null,
    [client, infoQuery.data, token, signOut, sessionEnded],
  );

  if (value) return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;

  if (infoQuery.isPending) {
    return (
      <div className="flex min-h-screen flex-col items-center justify-center gap-3 text-muted" role="status">
        <Mascot mood="operating" />
        <span className="flex items-center gap-2">
          <Spinner /> Connecting to meshi…
        </span>
      </div>
    );
  }

  if (infoQuery.error && !isUnauthorized(infoQuery.error)) {
    return (
      <div className="flex min-h-screen flex-col items-center justify-center gap-3 px-6 text-center">
        <Mascot mood="error" />
        <h1 className="text-base font-semibold">Cannot reach the meshi API</h1>
        <p className="max-w-md text-sm text-muted">{errorMessage(infoQuery.error)}</p>
        <div className="flex gap-2">
          <Button variant="primary" onClick={() => void infoQuery.refetch()}>
            Try again
          </Button>
          {token && <Button onClick={() => signOut()}>Use another token</Button>}
        </div>
      </div>
    );
  }

  return <LoginPage notice={notice} onSignedIn={signIn} />;
}
