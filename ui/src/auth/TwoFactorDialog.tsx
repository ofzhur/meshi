// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert } from 'lucide-react';
import { useId, useState } from 'react';
import { ApiError, errorMessage } from '../api/client';
import { useConfirmTotp, useNewRecoveryCodes, useStartTotp } from '../api/queries';
import type { TotpEnrollment } from '../api/types';
import { Button } from '../components/ui/Button';
import { Dialog } from '../components/ui/Dialog';
import { fieldAria } from '../components/ui/field';
import { Field, Input } from '../components/ui/form';
import { useToast } from '../components/ui/toast-context';
import { useAuth } from './auth-context';
import { cleanCode, isTotpCode } from './codes';
import { signInFailure } from './errors';
import { RecoveryCodesView, TotpSetup } from './MfaEnrollment';
import { PasswordInput } from './PasswordInput';

type Stage =
  | { kind: 'confirm' }
  | { kind: 'setup'; enrollment: TotpEnrollment }
  | { kind: 'codes'; codes: string[]; after: 'setup' | 'new-codes' };
type Action = 'codes' | 'authenticator';

/**
 * "Two-factor authentication" of a local user: set up TOTP, move it to a
 * new authenticator app, or make new recovery codes. Each starts with the
 * password (and the code, once enrolled).
 */
export function TwoFactorDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const [stage, setStage] = useState<Stage>({ kind: 'confirm' });
  if (!open) return null;
  const close = () => {
    setStage({ kind: 'confirm' });
    onClose();
  };
  return (
    <Dialog
      open
      onClose={close}
      title={stage.kind === 'codes' ? 'Save your recovery codes' : 'Two-factor authentication'}
      size="md"
      // The codes are shown once: the dialog closes through Continue only.
      busy={stage.kind === 'codes'}
    >
      <TwoFactor stage={stage} setStage={setStage} onDone={close} />
    </Dialog>
  );
}

function TwoFactor({ stage, setStage, onDone }: { stage: Stage; setStage: (s: Stage) => void; onDone: () => void }) {
  const { session } = useAuth();
  const toast = useToast();
  const confirmTotp = useConfirmTotp();
  // Set up in this dialog: the session still says what the sign-in used.
  const [enrolledHere, setEnrolledHere] = useState(false);
  const [action, setAction] = useState<Action>('codes');
  const enrolled = session?.principal.mfa === true || enrolledHere;

  if (stage.kind === 'setup') {
    return (
      <TotpSetup
        enrollment={stage.enrollment}
        label="Set up the authenticator app"
        onCancel={onDone}
        onConfirm={async (code) => {
          try {
            const answer = await confirmTotp.mutateAsync(code);
            setEnrolledHere(true);
            setStage({ kind: 'codes', codes: answer.recoveryCodes, after: 'setup' });
            return null;
          } catch (err) {
            if (err instanceof ApiError && err.status === 401 && err.code === 'invalid_credentials') {
              return 'The code is not right. Check that the time on your phone is right, and enter the newest code.';
            }
            if (err instanceof ApiError && err.status === 409) {
              setStage({ kind: 'confirm' });
              return null;
            }
            return signInFailure(err, 'code');
          }
        }}
      />
    );
  }
  if (stage.kind === 'codes') {
    return (
      <RecoveryCodesView
        codes={stage.codes}
        account={session?.principal.user ?? null}
        onContinue={() => {
          toast.success(stage.after === 'setup' ? 'Two-factor authentication is set up' : 'The new recovery codes are in use');
          onDone();
        }}
      />
    );
  }
  return (
    <ConfirmIdentity
      enrolled={enrolled}
      action={action}
      setAction={setAction}
      onCancel={onDone}
      onEnrollment={(enrollment) => setStage({ kind: 'setup', enrollment })}
      onCodes={(codes) => setStage({ kind: 'codes', codes, after: 'new-codes' })}
    />
  );
}

function ConfirmIdentity({
  enrolled,
  action,
  setAction,
  onCancel,
  onEnrollment,
  onCodes,
}: {
  enrolled: boolean;
  action: Action;
  setAction: (a: Action) => void;
  onCancel: () => void;
  onEnrollment: (e: TotpEnrollment) => void;
  onCodes: (codes: string[]) => void;
}) {
  const id = useId();
  const startTotp = useStartTotp();
  const newCodes = useNewRecoveryCodes();
  const [password, setPassword] = useState('');
  const [code, setCode] = useState('');
  const [error, setError] = useState<string | null>(null);
  const busy = startTotp.isPending || newCodes.isPending;

  const submit = async () => {
    const c = cleanCode(code);
    if (!password) return setError('Enter your password.');
    if (enrolled && !isTotpCode(c)) return setError('Enter the 6 digits your app shows.');
    setError(null);
    try {
      if (enrolled && action === 'codes') onCodes((await newCodes.mutateAsync({ password, code: c })).recoveryCodes);
      else onEnrollment(await startTotp.mutateAsync(enrolled ? { password, code: c } : { password }));
    } catch (err) {
      setCode('');
      if (err instanceof ApiError && err.status === 401 && err.code === 'invalid_credentials') {
        setError(enrolled ? 'The password or the code is not right.' : 'The password is not right.');
      } else setError(err instanceof ApiError ? signInFailure(err, 'password') : errorMessage(err));
    }
  };

  return (
    <form
      noValidate
      aria-label="Confirm it is you"
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
      className="space-y-4"
    >
      {enrolled ? (
        <>
          <p className="text-sm text-muted">
            Two-factor authentication is on: you sign in with your password and a code from your authenticator app.
          </p>
          <fieldset className="space-y-2">
            <legend className="mb-1 text-xs font-medium text-fg">What do you want to do?</legend>
            <Choice name={id} value="codes" checked={action === 'codes'} onChange={() => setAction('codes')}>
              Make new recovery codes. The old ones stop working.
            </Choice>
            <Choice name={id} value="authenticator" checked={action === 'authenticator'} onChange={() => setAction('authenticator')}>
              Move to a new authenticator app. The old app&apos;s codes stop working.
            </Choice>
          </fieldset>
        </>
      ) : (
        <p className="text-sm text-muted">
          Two-factor authentication is off for your account. Set it up with an authenticator app on your phone: you then
          sign in with your password and a code from the app.
        </p>
      )}
      <Field id={`${id}-password`} label="Password">
        <PasswordInput
          id={`${id}-password`}
          autoComplete="current-password"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          data-autofocus
        />
      </Field>
      {enrolled && (
        <Field id={`${id}-code`} label="Code" help="The 6-digit code from your authenticator app.">
          <Input
            {...fieldAria(`${id}-code`, null, true)}
            autoComplete="one-time-code"
            inputMode="numeric"
            spellCheck={false}
            mono
            value={code}
            onChange={(e) => setCode(e.target.value)}
          />
        </Field>
      )}
      {error && (
        <p
          role="alert"
          className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs text-rose-800 dark:bg-rose-500/10 dark:text-rose-300"
        >
          <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
          <span className="min-w-0">{error}</span>
        </p>
      )}
      <div className="flex justify-end gap-2">
        <Button onClick={onCancel} disabled={busy}>
          Cancel
        </Button>
        <Button type="submit" variant="primary" loading={busy}>
          {enrolled ? 'Continue' : 'Set up'}
        </Button>
      </div>
    </form>
  );
}

function Choice({
  name,
  value,
  checked,
  onChange,
  children,
}: {
  name: string;
  value: string;
  checked: boolean;
  onChange: () => void;
  children: string;
}) {
  return (
    <label className="flex cursor-pointer items-start gap-2 text-sm text-fg">
      <input type="radio" name={name} value={value} checked={checked} onChange={onChange} className="mt-0.5 accent-[var(--c-accent)]" />
      <span>{children}</span>
    </label>
  );
}
