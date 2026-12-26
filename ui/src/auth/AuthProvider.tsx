// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useQuery, useQueryClient } from '@tanstack/react-query';
import { CloudAlert } from 'lucide-react';
import { useCallback, useContext, useEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from 'react';
import { ApiClient, ApiError, errorMessage, isAuthUnavailable, isUnauthorized, retryAfterMs } from '../api/client';
import { qk } from '../api/keys';
import type { Session } from '../api/types';
import { Mascot } from '../components/Mascot';
import { Button } from '../components/ui/Button';
import { Spinner } from '../components/ui/Spinner';
import { ToastContext } from '../components/ui/toast-context';
import {
  AuthContext,
  canIn,
  idleMinutes,
  namespacesIn,
  permissionsFromInfo,
  readSignInError,
  sessionEndedNotice,
  SignInContext,
  storedToken,
  storeToken,
  TOKEN_REFUSED,
  withoutSignInError,
  writesAnywhere,
  type AuthValue,
  type CredentialKind,
  type SignInError,
  type SignInValue,
} from './auth-context';
import { signInErrorText } from './errors';
import { Factors, signedInJustNow } from './factor';
import { FactorDialog } from './FactorDialog';
import { openSessionChannel, type SessionChannel } from './idle';
import { LoginPage } from './LoginPage';
import { storeNewApp } from './newApp';
import { PageValues } from './page';
import { rememberedProvider, tokenBecomesSession } from './signin';

const UNAVAILABLE = 'meshi cannot check sign-ins right now; retrying';
const SIGNED_OUT_ELSEWHERE = 'You signed out in another tab.';

function openInBrowser(url: string): void {
  window.location.assign(url);
}

function reloadPage(): void {
  window.location.reload();
}

function signInErrorOfPage(): SignInError | null {
  try {
    return readSignInError(window.location.search);
  } catch {
    return null;
  }
}

/** Only addresses on the web: a provider's sign-out page. */
const isWebAddress = (url: string) => /^https?:\/\//i.test(url);

export interface AuthProviderProps {
  children: ReactNode;
  /** Opens a page outside meshi (the identity provider's sign-out); tests replace it. */
  openExternal?: (url: string) => void;
  /** Reads the page anew; tests replace it. */
  reload?: () => void;
}

/**
 * Holds how this tab signs in and what the principal may do. Without a
 * usable credential it shows the sign-in page; a 401 from any request
 * comes back here, and a 503 auth_unavailable shows a banner and keeps
 * the session.
 *
 * Without sign-in sessions (no publicURL, or another host) the tab keeps
 * a shared token in sessionStorage and sends it as a bearer token, as
 * before. With sessions the session cookie is the credential: a token
 * typed in is exchanged for a session and forgotten, where the server takes
 * it for one (tokenBecomesSession). On an http address a
 * local user's session needs the page value too (page.ts).
 */
export function AuthProvider({ children, openExternal = openInBrowser, reload = reloadPage }: AuthProviderProps) {
  const queryClient = useQueryClient();
  const [token, setToken] = useState<string | null>(storedToken);
  // The number of this tab's sign-in: every sign-in and sign-out counts
  // one up, and answers to requests of an earlier one no longer count.
  const [signInNo, setSignInNo] = useState(0);
  const [notice, setNotice] = useState<string | null>(null);
  const [signInError, setSignInError] = useState<SignInError | null>(signInErrorOfPage);
  const [unavailable, setUnavailable] = useState(false);

  const current = useRef({ token, signInNo });
  // Whether this sign-in has shown the app, and what it is.
  const shown = useRef(false);
  const credentialRef = useRef<CredentialKind | null>(null);
  const sessionRef = useRef<Session | null>(null);
  const unavailableRef = useRef(false);
  const retryTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const [page] = useState(() => new PageValues());
  // With a page value from before a reload, or with https, no other tab is asked.
  const [askTabs, setAskTabs] = useState(() => window.location.protocol === 'http:' && !page.has());

  const [factors] = useState(() => new Factors());
  const question = useSyncExternalStore(factors.subscribe, factors.asked);

  useEffect(() => {
    page.open();
    factors.open();
    return () => {
      page.close();
      factors.close();
    };
  }, [page, factors]);

  // The address keeps no signin_error: a reload would show it again.
  useEffect(() => {
    if (!signInErrorOfPage()) return;
    const { pathname, search, hash } = window.location;
    window.history.replaceState(window.history.state, '', pathname + withoutSignInError(search) + hash);
  }, []);

  const clearUnavailable = useCallback(() => {
    if (retryTimer.current) clearTimeout(retryTimer.current);
    retryTimer.current = null;
    if (!unavailableRef.current) return;
    unavailableRef.current = false;
    setUnavailable(false);
  }, []);

  useEffect(() => () => {
    if (retryTimer.current) clearTimeout(retryTimer.current);
  }, []);

  /** Starts sign-in number n+1 with nextToken; returns it. */
  const begin = useCallback(
    (nextToken: string | null, why: string | null, keepToken: boolean): number => {
      const n = current.current.signInNo + 1;
      current.current = { token: nextToken, signInNo: n };
      shown.current = false;
      credentialRef.current = null;
      sessionRef.current = null;
      storeToken(keepToken ? nextToken : null);
      storeNewApp(null);
      factors.forget();
      setAskTabs(false);
      clearUnavailable();
      queryClient.clear();
      setToken(nextToken);
      setSignInNo(n);
      setNotice(why);
      setSignInError(null);
      return n;
    },
    [queryClient, clearUnavailable, factors],
  );

  /** Forgets this tab's credentials and shows the sign-in page, saying why. */
  const leave = useCallback(
    (why: string | null) => {
      page.forget();
      begin(null, why, false);
    },
    [page, begin],
  );

  /** A 401 of a request that sign-in t, n made: signs out saying why, unless it is not the current one. */
  const endFor = useCallback(
    (t: string | null, n: number, why: unknown) => {
      const cur = current.current;
      if (cur.signInNo !== n || cur.token !== t) return;
      const text = typeof why === 'string' ? why : null;
      if (t !== null) {
        leave(text ?? TOKEN_REFUSED);
        return;
      }
      // Auth mode none has nothing to sign in with; a session that did not
      // show the app yet goes to the sign-in page anyway.
      if (credentialRef.current !== 'session' || !shown.current) return;
      leave(text ?? sessionEndedNotice(why, idleMinutes(sessionRef.current)));
    },
    [leave],
  );

  const markUnavailable = useCallback(
    (n: number, err: ApiError) => {
      if (current.current.signInNo !== n) return;
      if (!unavailableRef.current) {
        unavailableRef.current = true;
        setUnavailable(true);
      }
      if (retryTimer.current) return;
      retryTimer.current = setTimeout(() => {
        retryTimer.current = null;
        // Every query that failed or shows data tries again.
        void queryClient.invalidateQueries();
      }, retryAfterMs(err));
    },
    [queryClient],
  );

  const markAnswered = useCallback(
    (n: number) => {
      if (unavailableRef.current && current.current.signInNo === n) clearUnavailable();
    },
    [clearUnavailable],
  );

  const client = useMemo(
    () =>
      new ApiClient({
        token,
        onUnauthorized: (err) => endFor(token, signInNo, err),
        onUnavailable: (err) => markUnavailable(signInNo, err),
        onAnswer: () => markAnswered(signInNo),
        page,
        factor: factors,
      }),
    [token, signInNo, endFor, markUnavailable, markAnswered, page, factors],
  );
  const backFromSignIn = useCallback(() => void factors.back(client), [factors, client]);
  // The sign-in routes need no principal: no token, no callbacks.
  const publicClient = useMemo(() => new ApiClient({ token: null, page }), [page]);

  const methodsQuery = useQuery({
    queryKey: qk.authMethods,
    queryFn: ({ signal }) => publicClient.authMethods(signal),
    staleTime: 5 * 60_000,
  });
  const methods = methodsQuery.data ?? null;

  // A new tab on an http address has no page value, and the tab next to it
  // may: this one asks for it before it asks the API who it is.
  const methodsPending = methodsQuery.isPending && methodsQuery.failureCount === 0;
  const pageWanted = askTabs && methods?.pageValue === true;
  useEffect(() => {
    if (!pageWanted) return;
    let gone = false;
    void page.another('/session', null).then(() => {
      if (!gone) setAskTabs(false);
    });
    return () => {
      gone = true;
    };
  }, [pageWanted, page]);
  const mayAsk = token !== null || !askTabs || (!methodsPending && !pageWanted);

  // Without a token this finds out whether a session cookie holds, or
  // whether the API needs no credentials (--auth-mode none).
  const infoQuery = useQuery({
    queryKey: qk.info(token, signInNo),
    queryFn: ({ signal }) => client.info(signal),
    enabled: mayAsk,
    staleTime: 5 * 60_000,
    // One quick retry: the page says so when the API is away.
    retry: (count, err) => !isUnauthorized(err) && !isAuthUnavailable(err) && count < 1,
    retryDelay: 500,
  });
  const info = infoQuery.data;

  const sessionQuery = useQuery({
    queryKey: qk.session(token, signInNo),
    queryFn: ({ signal }) => client.session(signal),
    enabled: info !== undefined,
    staleTime: 60_000,
    retry: (count, err) => !isUnauthorized(err) && !isAuthUnavailable(err) && count < 1,
    retryDelay: 500,
  });

  const credential: CredentialKind | null = info ? (token !== null ? 'token' : info.authMode === 'none' ? 'none' : 'session') : null;
  // A 401 for the session of a tab that has no token: not signed in after all.
  const sessionRefused = credential === 'session' && isUnauthorized(sessionQuery.error);
  const session = sessionQuery.data ?? null;

  // The other tabs of this browser share the session cookie: a sign-out
  // in one shows the sign-in page in all.
  const channel = useRef<SessionChannel | null>(null);
  useEffect(() => {
    const ch = openSessionChannel((m) => {
      if (m.type !== 'signed-out') return;
      if (credentialRef.current === 'session' && shown.current) leave(SIGNED_OUT_ELSEWHERE);
    });
    channel.current = ch;
    return () => {
      channel.current = null;
      ch?.close();
    };
  }, [leave]);

  const signOut = useCallback(() => {
    if (credentialRef.current !== 'session') {
      leave(null);
      return;
    }
    // The session ends at the API first: until then this tab's cookie
    // would sign it in again.
    void publicClient.logout().then(
      (answer) => {
        leave(null);
        channel.current?.post({ type: 'signed-out' });
        const url = answer?.providerLogoutURL;
        if (url && isWebAddress(url)) openExternal(url);
      },
      () => leave(null),
    );
  }, [leave, publicClient, openExternal]);

  const sessionEnded = useCallback(
    (why?: unknown) => endFor(current.current.token, current.current.signInNo, why),
    [endFor],
  );

  const refreshSession = useCallback(
    () =>
      queryClient.fetchQuery({
        queryKey: qk.session(token, signInNo),
        queryFn: ({ signal }) => client.session(signal),
        staleTime: 0,
      }),
    [queryClient, client, token, signInNo],
  );

  const value = useMemo<AuthValue | null>(() => {
    if (!info || !credential || sessionQuery.isPending || sessionRefused) return null;
    const perms = session?.permissions ?? permissionsFromInfo(info);
    return {
      client,
      info,
      token,
      credential,
      session,
      can: (permission, namespace) => canIn(perms, permission, namespace),
      namespacesWith: (permission) => namespacesIn(perms, permission),
      readOnly: info.readOnly || !writesAnywhere(perms),
      unavailable,
      signOut,
      sessionEnded,
      refreshSession,
      factors,
    };
  }, [client, info, credential, session, sessionQuery.isPending, sessionRefused, token, unavailable, signOut, sessionEnded, refreshSession, factors]);

  useEffect(() => {
    credentialRef.current = credential;
    sessionRef.current = session;
    if (value) shown.current = true;
  });

  // Whose tickets count in this tab. A sign-in at a provider gives its ticket
  // in the first minute only: it is fetched before anybody needs it.
  useEffect(() => {
    if (!value || credential !== 'session') return;
    factors.setUser(session?.principal.user ?? null);
    if (session?.session && signedInJustNow(session)) void factors.afterSignIn(client, session.session.name, 'sign-in');
  }, [value, credential, session, client, factors]);

  // A sign-in in this tab that failed while the session before it goes on:
  // there is no sign-in page to say so.
  const toast = useContext(ToastContext);
  useEffect(() => {
    if (!value || !signInError) return;
    const why = signInErrorText(signInError, rememberedProvider(methods?.identityProviders));
    toast?.error('The sign-in failed', why.ref ? `${why.text} Reference: ${why.ref}.` : why.text);
    setSignInError(null);
  }, [value, signInError, methods, toast]);

  const signInValue = useMemo<SignInValue>(() => {
    // Why the session cookie this tab came with does not hold.
    const refusal = sessionRefused ? sessionQuery.error : infoQuery.error;
    const loadNotice =
      token === null && isUnauthorized(refusal) && (refusal as ApiError).code !== 'unauthorized' ? sessionEndedNotice(refusal) : null;
    return {
      methods,
      notice: notice ?? loadNotice,
      signInError,
      client: publicClient,
      signInWithToken: async (t: string) => {
        const exchange = tokenBecomesSession(methods);
        if (exchange) {
          try {
            await publicClient.loginToken(t);
            leave(null);
            return;
          } catch (err) {
            // A token meshi does not know stays refused. Without a session
            // now (503, 429), the token works as a bearer token, for this
            // page only.
            if (!(err instanceof ApiError) || err.status === 401 || err.status === 0) throw err;
          }
        }
        const tokenInfo = await new ApiClient({ token: t }).info();
        const n = begin(t, null, !exchange);
        queryClient.setQueryData(qk.info(t, n), tokenInfo);
      },
      signedIn: (newApp, factor) => {
        begin(null, null, false);
        storeNewApp(newApp ?? null);
        if (factor) factors.keep(factor);
      },
    };
  }, [methods, notice, signInError, publicClient, begin, leave, factors, queryClient, token, sessionRefused, sessionQuery.error, infoQuery.error]);

  if (value) {
    return (
      <AuthContext.Provider value={value}>
        {unavailable && <UnavailableBanner />}
        {children}
        {question && (
          <FactorDialog
            question={question}
            client={client}
            provider={methods?.identityProviders.find((p) => p.id === session?.principal.provider) ?? null}
            onDecline={factors.decline}
            onBack={backFromSignIn}
            onReload={reload}
          />
        )}
      </AuthContext.Provider>
    );
  }

  if (infoQuery.isPending || isAuthUnavailable(infoQuery.error) || (info && sessionQuery.isPending && !sessionRefused)) {
    return <Connecting unavailable={unavailable} />;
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

  // The sign-in page needs to know what to offer.
  if (methodsQuery.isPending) return <Connecting unavailable={false} />;

  return (
    <SignInContext.Provider value={signInValue}>
      <LoginPage />
    </SignInContext.Provider>
  );
}

function Connecting({ unavailable }: { unavailable: boolean }) {
  return (
    <div className="flex min-h-screen flex-col items-center justify-center gap-3 text-muted" role="status">
      <Mascot mood="operating" />
      <span className="flex items-center gap-2">
        <Spinner /> Connecting to meshi…
      </span>
      {unavailable && <span className="text-sm">{UNAVAILABLE}</span>}
    </div>
  );
}

/** Over the page while meshi cannot check sign-ins; requests are tried again after Retry-After. */
function UnavailableBanner() {
  return (
    <div
      role="status"
      data-testid="auth-unavailable"
      className="fixed inset-x-0 bottom-4 z-50 mx-auto flex w-fit max-w-[calc(100%-2rem)] items-center gap-2 rounded-md border border-amber-300 bg-amber-50 px-3 py-2 text-sm text-amber-900 shadow-md dark:border-amber-500/40 dark:bg-amber-950 dark:text-amber-200"
    >
      <CloudAlert className="size-4 shrink-0" aria-hidden />
      <span>{UNAVAILABLE}</span>
      <Spinner />
    </div>
  );
}
