// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ChevronRight, CircleAlert, ExternalLink, Eye, EyeOff, KeyRound, LogIn } from 'lucide-react';
import { useContext, useEffect, useId, useRef, useState, type ReactNode } from 'react';
import { ApiError } from '../api/client';
import type { MfaAnswer, SignInStep, TotpEnrollment } from '../api/types';
import { Logo } from '../components/Logo';
import { Scene } from '../components/Mascot';
import { ProjectCredit } from '../components/ProjectCredit';
import { Button } from '../components/ui/Button';
import { fieldAria } from '../components/ui/field';
import { Field, Input } from '../components/ui/form';
import { ToastContext } from '../components/ui/toast-context';
import { cn } from '../lib/util';
import { useSignIn } from './auth-context';
import { GENERIC_SIGN_IN_FAILURE, signInErrorText, signInFailure, STEP_EXPIRED } from './errors';
import { MfaStep } from './MfaStep';
import { RecoveryCodesView, TotpSetup } from './MfaEnrollment';
import { NEW_APP_MS } from './newApp';
import { NewPasswordForm } from './PasswordChange';
import { PasswordInput } from './PasswordInput';
import { ProviderButtons } from './ProviderButtons';
import { forgetRememberedProvider, otherHostURL, providersURL, rememberedProvider, tokenBecomesSession } from './signin';

const OR = new Intl.ListFormat('en', { type: 'disjunction' });

/** Where a local sign-in is. */
type Step =
  | { kind: 'start' }
  | { kind: 'mfa' }
  | { kind: 'enroll'; enrollment: TotpEnrollment }
  | { kind: 'codes'; codes: string[]; after: SignInStep }
  | { kind: 'password-change' };

const STEP_TITLES: Record<Exclude<Step['kind'], 'start'>, string> = {
  mfa: 'Two-factor authentication',
  enroll: 'Set up two-factor authentication',
  codes: 'Save your recovery codes',
  'password-change': 'Choose a new password',
};

/**
 * The sign-in page. Without sign-in sessions it asks for an API token, as
 * it always did. With sessions it offers the identity providers, the
 * local user form and, behind "Use an API token", the token; a local
 * sign-in then goes through its steps here (code, enrolment, new
 * password). What to offer comes from GET /api/v1/auth/methods
 * (useSignIn).
 */
export function LoginPage() {
  const s = useSignIn();
  const [step, setStep] = useState<Step>({ kind: 'start' });
  const [username, setUsername] = useState('');
  const [startError, setStartError] = useState<string | null>(null);
  // A recovery code was used: how many are left, said once signed in, with
  // the offer to set up a new app.
  const recoveryUsed = useRef<{ left: number | null } | null>(null);
  const toast = useContext(ToastContext);

  const methods = s.methods;
  const sessions = methods?.sessions === true;
  // The way to publicURL, for what does not work at this address.
  const providersAt = providersURL(methods);
  const elsewhere = otherHostURL(methods) ?? providersAt;
  const providers = (sessions && !providersAt && methods?.identityProviders) || [];
  const local = (sessions && methods?.local) || null;
  // The token field: as the server says, which hides it where no shared token
  // is set, or tokens.uiSignIn is off.
  const tokenShown = !methods || methods.tokens;
  const exchanged = tokenBecomesSession(methods);
  const somethingElse = local !== null || providers.length > 0;

  const [provider] = useState(() => (s.signInError ? rememberedProvider(methods?.identityProviders) : null));
  useEffect(() => forgetRememberedProvider(), []);
  const signInError = s.signInError ? signInErrorText(s.signInError, provider) : null;

  const backToStart = (why: string) => {
    setStep({ kind: 'start' });
    setStartError(why);
  };

  const done = ({ newAppTicket: ticket, factor }: SignInStep) => {
    const used = recoveryUsed.current;
    if (ticket) {
      s.signedIn({ ticket, codesLeft: used?.left ?? null, until: Date.now() + NEW_APP_MS });
      return;
    }
    if (used && toast) {
      toast.info(
        'You signed in with a recovery code',
        `${used.left === null ? 'It cannot be used again.' : `${used.left} ${used.left === 1 ? 'code is' : 'codes are'} left.`} Make new ones under Two-factor authentication in your account menu.`,
      );
    }
    s.signedIn(null, factor);
  };

  /** Goes to the step the API asked for; a sentence when that failed. */
  const advance = async (answer: SignInStep): Promise<string | null> => {
    switch (answer.next) {
      case 'done':
        done(answer);
        return null;
      case 'mfa':
        setStep({ kind: 'mfa' });
        return null;
      case 'password-change':
        setStep({ kind: 'password-change' });
        return null;
      case 'mfa-enrollment':
        try {
          // The secret is made here, once: the step cookie keeps it until
          // the first code confirms it.
          const enrollment = await s.client.startMfaEnrollment();
          setStep({ kind: 'enroll', enrollment });
          return null;
        } catch (err) {
          return signInFailure(err, 'code');
        }
      default:
        return GENERIC_SIGN_IN_FAILURE;
    }
  };

  const signInWithPassword = async (name: string, password: string): Promise<string | null> => {
    setUsername(name);
    setStartError(null);
    recoveryUsed.current = null;
    try {
      return await advance(await s.client.loginPassword(name, password));
    } catch (err) {
      return signInFailure(err, 'password');
    }
  };

  const verify = async (answer: MfaAnswer): Promise<string | null> => {
    try {
      const next = await s.client.loginMfa(answer);
      if ('recoveryCode' in answer) {
        recoveryUsed.current = { left: typeof next.recoveryCodesLeft === 'number' ? next.recoveryCodesLeft : null };
      }
      return await advance(next);
    } catch (err) {
      // A refused code starts again from the password: the answer never
      // tells which of the two was wrong.
      if (err instanceof ApiError && (err.status === 401 || err.status === 429)) {
        backToStart(signInFailure(err, 'code'));
        return null;
      }
      return signInFailure(err, 'code');
    }
  };

  const confirmEnrollment = async (code: string): Promise<string | null> => {
    try {
      const answer = await s.client.confirmMfaEnrollment(code);
      setStep({ kind: 'codes', codes: answer.recoveryCodes, after: { next: answer.next, factor: answer.factor } });
      return null;
    } catch (err) {
      if (err instanceof ApiError && err.status === 401 && err.code === 'invalid_credentials') {
        return 'The code is not right. Check that the time on your phone is right, and enter the newest code.';
      }
      if (err instanceof ApiError && (err.status === 401 || err.status === 429)) {
        backToStart(signInFailure(err, 'code'));
        return null;
      }
      return signInFailure(err, 'code');
    }
  };

  const changePassword = async (newPassword: string) => {
    try {
      const answer = await s.client.changeExpiredPassword(newPassword);
      return await advance(answer);
    } catch (err) {
      if (err instanceof ApiError && err.code === 'password_policy' && err.rules.length) return err.rules;
      if (err instanceof ApiError && err.status === 401) {
        backToStart(STEP_EXPIRED);
        return null;
      }
      return signInFailure(err, 'password');
    }
  };

  let body: ReactNode;
  switch (step.kind) {
    case 'mfa':
      body = <MfaStep onSubmit={verify} onCancel={() => setStep({ kind: 'start' })} />;
      break;
    case 'enroll':
      body = (
        <TotpSetup enrollment={step.enrollment} onConfirm={confirmEnrollment} onCancel={() => setStep({ kind: 'start' })} />
      );
      break;
    case 'codes':
      body = (
        <RecoveryCodesView
          codes={step.codes}
          account={username || null}
          onContinue={() => {
            void advance(step.after).then((problem) => problem && backToStart(problem));
          }}
        />
      );
      break;
    case 'password-change':
      body = (
        <>
          <p className="mb-4 text-sm text-muted">Your password is temporary or has expired. Choose a new one.</p>
          <NewPasswordForm
            local={local}
            label="Choose a new password"
            submitLabel="Change password"
            onSubmit={(v) => changePassword(v.newPassword)}
            onCancel={() => setStep({ kind: 'start' })}
          />
        </>
      );
      break;
    default:
      body = (
        <>
          {providers.length > 0 && <ProviderButtons providers={providers} />}
          {providers.length > 0 && (local || tokenShown) && <Divider />}
          {local && <LocalForm initialName={username} initialError={startError} onSubmit={signInWithPassword} />}
          {tokenShown &&
            (sessions && somethingElse ? (
              <TokenDisclosure exchanged={exchanged} />
            ) : (
              <TokenForm exchanged={exchanged} label="Sign in" autoFocus />
            ))}
          {elsewhere && (
            <p className="mt-5 border-t border-border pt-4 text-sm text-muted">
              Sign in with {providersAt ? OR.format((methods?.identityProviders ?? []).map((p) => p.displayName)) : 'an account'} at{' '}
              <a href={elsewhere.href} className="inline-flex items-center gap-1 font-medium text-accent-text hover:underline">
                {elsewhere.href.replace(/\/$/, '')}
                <ExternalLink className="size-3" aria-hidden />
              </a>
            </p>
          )}
          {!tokenShown && !somethingElse && !elsewhere && (
            <p className="text-sm text-muted">
              Nobody can sign in here yet: neither users nor a shared token is set up for this page. meshi&apos;s log says why.
            </p>
          )}
        </>
      );
  }

  return (
    <main className="grid min-h-screen bg-bg xl:grid-cols-[minmax(0,1fr)_480px]">
      {/* The control room: always dark, whatever the theme. The scene is
          pixel art and is shown at exactly 1x or 2x. */}
      <section
        aria-label="meshi"
        className="hidden flex-col items-center justify-center gap-6 bg-[#0f1117] p-10 text-[#ece9e4] xl:flex"
      >
        <Scene name="mission" className="w-[672px] rounded-lg ring-1 ring-white/10" />
        <p className="max-w-[672px] text-center text-sm text-[#9aa1ad]">
          Benihime runs the datacenter's mission control: she lists your servers at the ISPs, reads their hardware and keeps
          them ready for your clusters.
        </p>
      </section>
      <div className="flex items-center justify-center px-4 py-10">
        <div className="w-full max-w-sm">
          <div className="mb-6 flex flex-col items-center gap-3 text-center">
            <Scene
              name="mission"
              className="hidden w-[336px] rounded-lg bg-[#0f1117] ring-1 ring-border sm:block xl:hidden"
              decorative
            />
            <Logo size={64} />
            <div>
              <h1 className="text-xl font-semibold tracking-tight">meshi</h1>
              <p className="text-sm text-muted">CAPSHI inventory</p>
            </div>
          </div>
          <div className="rounded-xl border border-border bg-surface p-6 shadow-sm" data-testid="sign-in-card">
            {step.kind !== 'start' ? (
              <h2 className="mb-4 text-base font-semibold">{STEP_TITLES[step.kind]}</h2>
            ) : (
              sessions && <h2 className="mb-4 text-center text-base font-semibold">Sign in to meshi</h2>
            )}
            {s.notice && step.kind === 'start' && (
              <p
                role="status"
                className="mb-4 rounded-md bg-amber-50 px-3 py-2 text-xs text-amber-800 dark:bg-amber-500/10 dark:text-amber-300"
              >
                {s.notice}
              </p>
            )}
            {signInError && step.kind === 'start' && (
              <div
                role="alert"
                data-testid="sign-in-error"
                className="mb-4 flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs text-rose-800 dark:bg-rose-500/10 dark:text-rose-300"
              >
                <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                <div className="min-w-0 space-y-1">
                  <p>{signInError.text}</p>
                  {signInError.ref && (
                    <p>
                      Reference: <span className="font-mono select-all">{signInError.ref}</span>
                    </p>
                  )}
                </div>
              </div>
            )}
            {body}
          </div>
          <ProjectCredit className="mt-6 justify-center" />
        </div>
      </div>
    </main>
  );
}

function Divider() {
  return (
    <div className="my-5 flex items-center gap-3 text-xs text-muted" role="separator" aria-label="or">
      <span className="h-px flex-1 bg-border" />
      or
      <span className="h-px flex-1 bg-border" />
    </div>
  );
}

/** User name and password of a local user. */
function LocalForm({
  initialName,
  initialError,
  onSubmit,
}: {
  initialName: string;
  /** Why the last attempt failed at a later step. */
  initialError: string | null;
  /** Resolves to null when the sign-in moved on, else to the sentence to show. */
  onSubmit: (name: string, password: string) => Promise<string | null>;
}) {
  const id = useId();
  const [name, setName] = useState(initialName);
  const [password, setPassword] = useState('');
  const [error, setError] = useState<string | null>(initialError);
  const [busy, setBusy] = useState(false);

  const submit = async () => {
    const n = name.trim();
    if (!n || !password) {
      setError(!n ? 'Enter your user name.' : 'Enter your password.');
      return;
    }
    setBusy(true);
    setError(null);
    const problem = await onSubmit(n, password);
    // On success the page moves to the next step and this form goes away.
    if (problem !== null) {
      setError(problem);
      setPassword('');
      setBusy(false);
    }
  };

  return (
    <form
      noValidate
      aria-label="Sign in"
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
      className="space-y-4"
    >
      <Field id={`${id}-user`} label="User name">
        <Input
          id={`${id}-user`}
          autoComplete="username"
          autoCapitalize="off"
          spellCheck={false}
          value={name}
          onChange={(e) => setName(e.target.value)}
          autoFocus={!initialName}
        />
      </Field>
      <Field id={`${id}-password`} label="Password">
        <PasswordInput
          id={`${id}-password`}
          autoComplete="current-password"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          autoFocus={!!initialName}
        />
      </Field>
      {error && (
        <p
          role="alert"
          className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs text-rose-800 dark:bg-rose-500/10 dark:text-rose-300"
        >
          <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0">{error}</span>
        </p>
      )}
      <Button type="submit" variant="primary" className="w-full justify-center" loading={busy} icon={<LogIn className="size-4" />}>
        Sign in
      </Button>
    </form>
  );
}

/** "Use an API token": the token form, folded away below the other ways. */
function TokenDisclosure({ exchanged }: { exchanged: boolean }) {
  const id = useId();
  const [open, setOpen] = useState(false);
  return (
    <div className="mt-5 border-t border-border pt-4">
      <button
        type="button"
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        onClick={() => setOpen((o) => !o)}
        className="flex cursor-pointer items-center gap-1 text-sm font-medium text-muted hover:text-fg"
      >
        <ChevronRight className={cn('size-4 transition-transform', open && 'rotate-90')} aria-hidden />
        Use an API token
      </button>
      {open && (
        <div id={id} className="mt-3">
          <TokenForm exchanged={exchanged} label="Sign in with an API token" autoFocus />
        </div>
      )}
    </div>
  );
}

/** The shared token: exchanged for a session, or kept for this tab. */
function TokenForm({ exchanged, label, autoFocus }: { exchanged: boolean; label: string; autoFocus?: boolean }) {
  const s = useSignIn();
  const id = useId();
  const [token, setToken] = useState('');
  const [show, setShow] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const submit = async () => {
    const t = token.trim();
    if (!t) {
      setError('Paste an API token.');
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await s.signInWithToken(t);
    } catch (err) {
      setError(signInFailure(err, 'token'));
      setBusy(false);
    }
  };

  const tokenId = `${id}-token`;
  const help = exchanged
    ? 'The admin or viewer token from the meshi tokens Secret. meshi makes a session of it and does not keep the token.'
    : 'The admin or viewer token from the meshi tokens Secret. It is kept for this browser tab only.';
  return (
    <form
      noValidate
      aria-label={label}
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
    >
      <Field id={tokenId} label="API token" error={error} help={help}>
        <div className="relative">
          <KeyRound className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-subtle" aria-hidden />
          <Input
            {...fieldAria(tokenId, error, true)}
            type={show ? 'text' : 'password'}
            autoComplete="off"
            spellCheck={false}
            mono
            className="pr-9 pl-8"
            value={token}
            onChange={(e) => setToken(e.target.value)}
            autoFocus={autoFocus}
          />
          <button
            type="button"
            onClick={() => setShow((v) => !v)}
            aria-label={show ? 'Hide token' : 'Show token'}
            className="absolute top-1/2 right-1.5 flex size-6 -translate-y-1/2 cursor-pointer items-center justify-center rounded text-muted hover:text-fg"
          >
            {show ? <EyeOff className="size-3.5" /> : <Eye className="size-3.5" />}
          </button>
        </div>
      </Field>
      <Button type="submit" variant="primary" className="mt-5 w-full justify-center" loading={busy} icon={<LogIn className="size-4" />}>
        Sign in
      </Button>
    </form>
  );
}
