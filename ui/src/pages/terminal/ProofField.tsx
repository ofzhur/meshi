// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ExternalLink } from 'lucide-react';
import { useId, useState } from 'react';
import { useAuthMethods } from '../../api/queries';
import { useAuth } from '../../auth/auth-context';
import { providerHref, rememberProvider, returnPath } from '../../auth/signin';
import { TwoFactorDialog } from '../../auth/TwoFactorDialog';
import { Button, ButtonLink } from '../../components/ui/Button';
import { fieldAria } from '../../components/ui/field';
import { Field, Input } from '../../components/ui/form';
import { Spinner } from '../../components/ui/Spinner';
import { formatRelative } from '../../lib/format';
import type { CodeEntry, Proof } from './proof';

/** The field for a code of the person's app. It is always outside of the terminal's own area. */
export function CodeField({ code, autoFocus = false }: { code: CodeEntry; autoFocus?: boolean }) {
  const id = `${useId()}-code`;
  return (
    <Field id={id} label="Code from your authenticator app" error={code.error} help="The 6 digits that it shows now.">
      <Input
        {...fieldAria(id, code.error, true)}
        ref={code.field}
        className="max-w-40"
        autoComplete="one-time-code"
        inputMode="numeric"
        autoCapitalize="off"
        spellCheck={false}
        mono
        value={code.value}
        disabled={code.busy}
        autoFocus={autoFocus}
        onChange={(e) => code.change(e.target.value)}
      />
    </Field>
  );
}

/** What helps somebody who gets no ticket, by the API's reason. */
const HELP: Record<string, string> = {
  shared_token: '',
  not_signed_in: '',
  provider: 'A terminal is for whom meshi can ask for a second factor: a user of meshi itself with an app, or somebody of a provider that tells of one. An administrator of the users can give you such a user.',
  no_max_auth_age: 'Whoever runs meshi can set it. Until then sign in as a user of meshi itself with an app.',
  long_max_auth_age: 'Whoever runs meshi can shorten it. Until then sign in as a user of meshi itself with an app.',
  not_shown: 'Sign in again, and use your second factor there. If it does not ask for one, whoever runs it has to require it.',
};

/**
 * What the page asks for in place of a code, or why this person gets no terminal;
 * nothing for somebody who has a ticket, and for whom the field is.
 */
export function ProofNote({ proof }: { proof: Proof }) {
  const [settingUp, setSettingUp] = useState(false);
  const { now } = proof;
  switch (now.way) {
    case 'ticket':
    case 'code':
      return null;
    case 'looking':
      return (
        <p role="status" className="flex items-center gap-2 text-sm text-muted">
          <Spinner className="size-3.5" /> One moment…
        </p>
      );
    case 'sign_in':
      return <SignInAgain />;
    case 'unknown':
      return (
        <div className="space-y-2 text-sm">
          <p role="alert">{now.message}</p>
          <Button size="sm" onClick={proof.again}>
            Try again
          </Button>
        </div>
      );
  }
  const help = HELP[now.reason] ?? '';
  return (
    <div className="space-y-2 text-sm" data-testid="no-factor">
      <p role="alert">
        <strong className="font-semibold">You cannot open a terminal, since meshi cannot check your second factor.</strong> {now.message}{' '}
        {help}
      </p>
      {now.reason === 'no_app' && (
        <Button size="sm" onClick={() => setSettingUp(true)}>
          Set up an app…
        </Button>
      )}
      {(now.reason === 'too_many_codes' || now.reason === 'provider_gone') && <SignOut />}
      {now.reason === 'not_shown' && <SignInAgain bare />}
      <TwoFactorDialog
        open={settingUp}
        onClose={() => {
          setSettingUp(false);
          proof.again();
        }}
      />
    </div>
  );
}

function SignOut() {
  const { signOut } = useAuth();
  return (
    <Button size="sm" onClick={signOut}>
      Sign out and in again
    </Button>
  );
}

/** Another sign-in at the person's provider, which comes back to this page; bare leaves out when the last one was. */
function SignInAgain({ bare = false }: { bare?: boolean }) {
  const { session } = useAuth();
  const methods = useAuthMethods();
  const provider = methods.data?.identityProviders.find((p) => p.id === session?.principal.provider) ?? null;
  const name = provider?.displayName ?? 'your identity provider';
  const href = provider?.available ? providerHref(provider.loginURL, returnPath()) : null;
  return (
    <div className="space-y-2 text-sm" data-testid="sign-in-again">
      {!bare && (
        <p>
          Your sign-in at {name} was {formatRelative(session?.principal.authTime ?? session?.session?.createdAt)}, and a terminal needs
          a newer one.
        </p>
      )}
      <p>
        <strong className="font-semibold">Sign in again. That ends the terminals you have open</strong>, in this browser, since your
        session ends with it. You come back to this page.
      </p>
      {href ? (
        <ButtonLink href={href} variant="primary" onClick={() => provider && rememberProvider(provider.id)} icon={<ExternalLink className="size-4" aria-hidden />}>
          Sign in with {name}
        </ButtonLink>
      ) : (
        <p role="alert">A sign-in with {name} is not possible right now. Try again later.</p>
      )}
    </div>
  );
}
