// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { Eye, EyeOff, KeyRound, LogIn } from 'lucide-react';
import { useId, useState } from 'react';
import { ApiClient, ApiError, errorMessage } from '../api/client';
import type { Info } from '../api/types';
import { Logo } from '../components/Logo';
import { Scene } from '../components/Mascot';
import { Button } from '../components/ui/Button';
import { fieldAria } from '../components/ui/field';
import { Field, Input } from '../components/ui/form';

export function LoginPage({
  notice,
  onSignedIn,
}: {
  notice: string | null;
  onSignedIn: (token: string, info: Info) => void;
}) {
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
      const info = await new ApiClient({ token: t }).info();
      onSignedIn(t, info);
    } catch (err) {
      setError(
        err instanceof ApiError && err.status === 401
          ? 'The API did not accept this token. Check that it is the admin or viewer token of this meshi.'
          : errorMessage(err),
      );
      setBusy(false);
    }
  };

  const tokenId = `${id}-token`;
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
          Benihime runs the datacenter's mission control: she lists your servers at the ISPs, reads their
          hardware and keeps them ready for your clusters.
        </p>
      </section>
      <div className="flex items-center justify-center px-4 py-10">
        <div className="w-full max-w-sm">
          <div className="mb-6 flex flex-col items-center gap-3 text-center">
            <Scene name="mission" className="hidden w-[336px] rounded-lg bg-[#0f1117] ring-1 ring-border sm:block xl:hidden" decorative />
            <Logo size={64} />
            <div>
              <h1 className="text-xl font-semibold tracking-tight">meshi</h1>
              <p className="text-sm text-muted">CAPSHI inventory</p>
            </div>
          </div>
            <form
              noValidate
              aria-label="Sign in"
              className="rounded-xl border border-border bg-surface p-6 shadow-sm"
              onSubmit={(e) => {
                e.preventDefault();
                void submit();
              }}
            >
              {notice && (
                <p role="status" className="mb-4 rounded-md bg-amber-50 px-3 py-2 text-xs text-amber-800 dark:bg-amber-500/10 dark:text-amber-300">
                  {notice}
                </p>
              )}
              <Field
                id={tokenId}
                label="API token"
                error={error}
                help="The admin or viewer token from the meshi tokens Secret. It is kept for this browser tab only."
              >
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
                    autoFocus
                  />
                  <button
                    type="button"
                    onClick={() => setShow((s) => !s)}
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
        </div>
      </div>
    </main>
  );
}
