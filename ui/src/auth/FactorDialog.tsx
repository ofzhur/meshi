// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, ExternalLink } from 'lucide-react';
import { useEffect, useId, useRef, useState } from 'react';
import { ApiError, errorMessage, type ApiClient } from '../api/client';
import type { ProviderButton } from '../api/types';
import { Button, ButtonLink } from '../components/ui/Button';
import { Dialog } from '../components/ui/Dialog';
import { fieldAria } from '../components/ui/field';
import { Field, Input } from '../components/ui/form';
import { Spinner } from '../components/ui/Spinner';
import { cleanCode, isTotpCode } from './codes';
import { tryAgainIn } from './errors';
import { SIGNED_IN_AGAIN, type FactorQuestion } from './factor';
import { providerHref } from './signin';

export interface FactorDialogProps {
  question: FactorQuestion;
  /** Of the session; proveFactor keeps the ticket, which answers the question. */
  client: ApiClient;
  /** With way sign_in: the provider the person signed in at. */
  provider: ProviderButton | null;
  /** The person does not answer. */
  onDecline: () => void;
  /** The person is back from another tab, where they may have signed in again. */
  onBack: () => void;
  /** Reads the page anew, for the user who is signed in now. */
  onReload: () => void;
}

/**
 * Asks for the second factor again, on top of what the person is doing: that
 * goes on once it has the answer, and nothing they typed is lost.
 */
export function FactorDialog({ question, client, provider, onDecline, onBack, onReload }: FactorDialogProps) {
  if (question.otherUser !== undefined) return <OtherUser user={question.otherUser} onDecline={onDecline} onReload={onReload} />;
  if (question.way === 'sign_in') return <SignInAgain question={question} provider={provider} onDecline={onDecline} onBack={onBack} />;
  return <CodeAgain question={question} client={client} onDecline={onDecline} />;
}

/** The sentence for a code that meshi did not take. */
function codeProblem(err: unknown): string {
  if (!(err instanceof ApiError)) return errorMessage(err);
  // Only a meshi from before this question, during an update: another one asked.
  if (err.status === 404) return 'The meshi that answered cannot check codes here yet: an update is under way. Try again in a minute.';
  if (err.status === 429) return `Too many attempts. Try again ${tryAgainIn(err.retryAfter)}.`;
  if (err.code === 'auth_unavailable') return 'meshi cannot check codes right now. Try again in a minute.';
  return errorMessage(err);
}

/** A person with an authenticator app: a code of it. */
function CodeAgain({ question, client, onDecline }: Pick<FactorDialogProps, 'question' | 'client' | 'onDecline'>) {
  const id = `${useId()}-code`;
  const [value, setValue] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const field = useRef<HTMLInputElement>(null);

  const submit = async () => {
    const code = cleanCode(value);
    if (!isTotpCode(code)) {
      setError('Enter the 6 digits your app shows. A recovery code does not count here.');
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await client.proveFactor({ code, for: question.purpose.for });
    } catch (err) {
      setError(codeProblem(err));
      setValue('');
      setBusy(false);
      // The browser took the focus from the button that sent the code.
      field.current?.focus();
    }
  };

  return (
    <Dialog
      open
      onClose={onDecline}
      title="Enter a code from your app"
      size="sm"
      busy={busy}
      onSubmit={() => void submit()}
      footer={
        <>
          <Button onClick={onDecline} disabled={busy}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={busy}>
            Continue
          </Button>
        </>
      }
    >
      <div className="space-y-4" data-testid="factor-dialog">
        <p className="text-sm text-muted">
          To {question.purpose.what}, meshi asks again for your second factor: being signed in is not enough to let
          somebody in or to give a right. After that it does not ask again for a while.
        </p>
        <Field id={id} label="Code" error={error} help="The 6 digits that your authenticator app shows now.">
          <Input
            {...fieldAria(id, error, true)}
            ref={field}
            autoComplete="one-time-code"
            inputMode="numeric"
            autoCapitalize="off"
            spellCheck={false}
            mono
            value={value}
            onChange={(e) => setValue(e.target.value)}
            data-autofocus
          />
        </Field>
        <p className="text-xs text-muted">
          If you cancel, nothing is changed, and what you typed stays. Without your phone: sign in again with a recovery
          code, and set up a new app then.
        </p>
      </div>
    </Dialog>
  );
}

/** A person of an identity provider: another sign-in there, in a tab of its own, so that this one keeps what they typed. */
function SignInAgain({ question, provider, onDecline, onBack }: Omit<FactorDialogProps, 'client' | 'onReload'>) {
  const [opened, setOpened] = useState(false);
  const href = provider?.available ? providerHref(provider.loginURL, `${SIGNED_IN_AGAIN}?for=${question.purpose.for}`) : null;
  const name = provider?.displayName ?? 'your identity provider';
  const what = question.purpose;

  // The other tab tells this one; where it cannot, this one asks when the person is back.
  useEffect(() => {
    if (!opened) return;
    const onVisible = () => {
      if (document.visibilityState === 'visible') onBack();
    };
    document.addEventListener('visibilitychange', onVisible);
    return () => document.removeEventListener('visibilitychange', onVisible);
  }, [opened, onBack]);

  return (
    <Dialog
      open
      onClose={onDecline}
      title="Sign in again"
      size="sm"
      footer={
        <>
          <Button onClick={onDecline}>Cancel</Button>
          {href && (
            <ButtonLink
              href={href}
              target="_blank"
              rel="noopener"
              onClick={() => setOpened(true)}
              variant={opened ? 'secondary' : 'primary'}
              icon={<ExternalLink className="size-4" aria-hidden />}
              data-autofocus
            >
              {opened ? 'Open it again' : `Sign in with ${name}`}
            </ButtonLink>
          )}
        </>
      }
    >
      <div className="space-y-4 text-sm text-muted" data-testid="factor-dialog">
        <p>
          To {what.what}, meshi asks again for your second factor, and {name} checks that: being signed in is not enough to
          let somebody in or to give a right. After that it does not ask again for a while.
        </p>
        {href ? (
          <p>The sign-in opens in a new tab. This page waits for it and then goes on by itself.</p>
        ) : (
          <p role="alert" className="text-fg">
            A sign-in with {name} is not possible right now. Try again later.
          </p>
        )}
        {opened && (
          <p role="status" className="flex items-center gap-2 text-fg">
            <Spinner className="size-3.5" /> Waiting for your sign-in in the other tab…
          </p>
        )}
        <p className="text-xs">If you cancel, nothing is changed, and what you typed stays.</p>
      </div>
    </Dialog>
  );
}

/** In another tab somebody else signed in: this page would do the change as them. */
function OtherUser({ user, onDecline, onReload }: { user: string } & Pick<FactorDialogProps, 'onDecline' | 'onReload'>) {
  return (
    <Dialog
      open
      onClose={onDecline}
      title="Somebody else signed in"
      size="sm"
      footer={
        <>
          <Button onClick={onDecline}>Cancel</Button>
          <Button variant="primary" onClick={onReload} data-autofocus>
            Reload the page
          </Button>
        </>
      }
    >
      <p role="alert" className="flex items-start gap-2 text-sm text-fg" data-testid="factor-dialog">
        <CircleAlert className="mt-0.5 size-4 shrink-0 text-muted" aria-hidden />
        <span>
          In another tab {user} signed in, and this browser is theirs now. Nothing was changed here. Reload the page to go on
          as {user}; what you typed is lost then.
        </span>
      </p>
    </Dialog>
  );
}
