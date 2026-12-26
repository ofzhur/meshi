// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert } from 'lucide-react';
import { useId, useState } from 'react';
import { ApiError, errorMessage } from '../api/client';
import { useConfirmTotp, useNewRecoveryCodes, useStartRecoveredTotp, useStartTotp } from '../api/queries';
import type { TotpEnrollment } from '../api/types';
import { Button } from '../components/ui/Button';
import { Dialog } from '../components/ui/Dialog';
import { fieldAria } from '../components/ui/field';
import { Field, Input } from '../components/ui/form';
import { useToast } from '../components/ui/toast-context';
import { PROJECT_URL } from '../lib/project';
import { useAuth } from './auth-context';
import { cleanCode, isTotpCode } from './codes';
import { newAppCodeProblem, signInFailure } from './errors';
import { RecoveryCodesView, TotpSetup } from './MfaEnrollment';
import { clockTime, STEP_MINUTES, storedNewApp, storeNewApp, type NewAppOffer } from './newApp';
import { PasswordInput } from './PasswordInput';

type Later =
  | { kind: 'setup'; enrollment: TotpEnrollment }
  | { kind: 'codes'; codes: string[]; after: 'setup' | 'new-codes' };
/** Why a set-up ended without a new app: its time ran out, or meshi takes no more codes in it. */
type Ended = 'over' | 'too-many';
type Stage = { kind: 'confirm'; ended?: Ended } | Later;
type Action = 'codes' | 'authenticator';

const WARNING = 'rounded-md bg-amber-50 px-3 py-2 text-xs text-amber-800 dark:bg-amber-500/10 dark:text-amber-300';

const TOO_MANY_CODES = 'Too many codes were not right, and meshi takes no more for that QR code.';

/** What to do when nobody else can reset the two-factor authentication. */
const LOCKED_OUT_HELP = `${PROJECT_URL}/blob/main/docs/authentication.md#a-locked-out-administrator`;

/**
 * "Two-factor authentication" of a local user: set up TOTP, move it to a
 * new authenticator app, or make new recovery codes. Each starts with the
 * password (and, once enrolled, a code of the app or a recovery code).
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

/**
 * After a sign-in with a recovery code: "Phone lost? Set up a new app now",
 * without the password and another code, which there may be none of. Nothing
 * after any other sign-in.
 */
export function NewAppDialog() {
  const [offer, setOffer] = useState(storedNewApp);
  const [stage, setStage] = useState<{ kind: 'offer'; tooMany?: boolean } | { kind: 'over' } | Later>({ kind: 'offer' });
  if (!offer) return null;
  const close = () => {
    storeNewApp(null);
    setOffer(null);
  };
  // The ticket is not older than the set-up it started: with that over, it is over too.
  const over = () => {
    storeNewApp(null);
    setStage({ kind: 'over' });
  };
  return (
    <Dialog
      open
      onClose={close}
      title={stage.kind === 'codes' ? 'Save your recovery codes' : 'Phone lost? Set up a new app now'}
      size="md"
      // The offer comes once: its own buttons take or decline it.
      busy={stage.kind !== 'over'}
    >
      {stage.kind === 'offer' ? (
        <NewApp
          offer={offer}
          tooMany={stage.tooMany === true}
          onDecline={close}
          onEnrollment={(enrollment) => setStage({ kind: 'setup', enrollment })}
          onOver={over}
        />
      ) : stage.kind === 'over' ? (
        <NewAppOver last={offer.codesLeft === 0} onClose={close} />
      ) : (
        <NewAppStages
          stage={stage}
          onCodes={(codes) => {
            // The new app ended the ticket.
            storeNewApp(null);
            setStage({ kind: 'codes', codes, after: 'setup' });
          }}
          // The ticket still holds after too many codes: with the last recovery code used it is the only way.
          onBack={(why) => (why === 'over' ? over() : setStage({ kind: 'offer', tooMany: why === 'too-many' }))}
          onDone={close}
        />
      )}
    </Dialog>
  );
}

function NewApp({
  offer,
  tooMany,
  onDecline,
  onEnrollment,
  onOver,
}: {
  offer: NewAppOffer;
  /** meshi took no more codes in the set-up before. */
  tooMany: boolean;
  onDecline: () => void;
  onEnrollment: (e: TotpEnrollment) => void;
  /** meshi does not take the ticket any more. */
  onOver: () => void;
}) {
  const start = useStartRecoveredTotp();
  const [error, setError] = useState<string | null>(tooMany ? TOO_MANY_CODES : null);
  const last = offer.codesLeft === 0;

  const submit = async () => {
    setError(null);
    try {
      onEnrollment(await start.mutateAsync(offer.ticket));
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) return onOver();
      setError(err instanceof ApiError ? signInFailure(err, 'code') : errorMessage(err));
    }
  };

  return (
    <div className="space-y-4">
      <p className="text-sm text-muted">
        You signed in with a recovery code. It cannot be used again{last ? ', and it was the last one.' : '.'}
        {offer.codesLeft !== null && !last && ` ${offer.codesLeft} ${offer.codesLeft === 1 ? 'code is' : 'codes are'} left.`}
      </p>
      <p className="text-sm text-muted">
        If you no longer have your authenticator app, set up a new one now: the old app and the old recovery codes stop
        working, and you get new codes. You can begin until {clockTime(offer.until)}; later this needs your password and
        another code.
      </p>
      {last && (
        <p className={WARNING}>
          If your old app is gone and you do not set up a new one now, you cannot sign in again: only an administrator can
          help then. If you still have the old app, make new recovery codes under Two-factor authentication in your account
          menu.
        </p>
      )}
      <Problem text={error} />
      <div className="flex justify-end gap-2">
        <Button onClick={onDecline} disabled={start.isPending}>
          Not now
        </Button>
        <Button variant="primary" onClick={() => void submit()} loading={start.isPending} data-autofocus>
          Set up a new app
        </Button>
      </div>
    </div>
  );
}

/** The offer is over, and what is left to do. */
function NewAppOver({ last, onClose }: { last: boolean; onClose: () => void }) {
  return (
    <div className="space-y-4">
      <p role="alert" className="text-sm text-fg">
        The time to set up a new app is over, or your account changed meanwhile. No new app was set up here.
      </p>
      {last ? (
        <p className={WARNING}>
          Your last recovery code is used. If your old app is gone, you cannot sign in again once this session ends. Ask
          another administrator now to reset your two-factor authentication.{' '}
          <a href={LOCKED_OUT_HELP} target="_blank" rel="noreferrer" className="font-medium underline">
            When there is no other administrator
          </a>
        </p>
      ) : (
        <p className="text-sm text-muted">
          You can still do it with your password and another recovery code: Two-factor authentication in your account menu,
          Move to a new authenticator app.
        </p>
      )}
      <div className="flex justify-end">
        <Button variant="primary" onClick={onClose} data-autofocus>
          Continue
        </Button>
      </div>
    </div>
  );
}

/** What both dialogs share: the first code of the new app, then the recovery codes. */
function NewAppStages({
  stage,
  onCodes,
  onBack,
  onDone,
}: {
  stage: Later;
  /** The app is set up, with these recovery codes. */
  onCodes: (codes: string[]) => void;
  /** Cancelled, or the enrolment ended without an app. */
  onBack: (why: 'cancelled' | Ended) => void;
  onDone: () => void;
}) {
  const { session } = useAuth();
  const toast = useToast();
  const confirmTotp = useConfirmTotp();
  if (stage.kind === 'setup') {
    return (
      <TotpSetup
        enrollment={stage.enrollment}
        label="Set up the authenticator app"
        minutes={STEP_MINUTES}
        onCancel={() => onBack('cancelled')}
        onConfirm={async (code) => {
          try {
            onCodes((await confirmTotp.mutateAsync(code)).recoveryCodes);
            return null;
          } catch (err) {
            const wrong = newAppCodeProblem(err);
            if (wrong) return wrong;
            if (err instanceof ApiError && err.status === 409) {
              onBack(err.reason === 'too_many_codes' ? 'too-many' : 'over');
              return null;
            }
            return signInFailure(err, 'code');
          }
        }}
      />
    );
  }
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

function TwoFactor({ stage, setStage, onDone }: { stage: Stage; setStage: (s: Stage) => void; onDone: () => void }) {
  const { session } = useAuth();
  // Set up in this dialog: the session still says what the sign-in used.
  const [enrolledHere, setEnrolledHere] = useState(false);
  const [action, setAction] = useState<Action>('codes');
  const enrolled = session?.principal.mfa === true || enrolledHere;

  if (stage.kind !== 'confirm') {
    return (
      <NewAppStages
        stage={stage}
        onCodes={(codes) => {
          setEnrolledHere(true);
          setStage({ kind: 'codes', codes, after: 'setup' });
        }}
        onBack={(why) => (why === 'cancelled' ? onDone() : setStage({ kind: 'confirm', ended: why }))}
        onDone={onDone}
      />
    );
  }
  return (
    <ConfirmIdentity
      enrolled={enrolled}
      ended={stage.ended ?? null}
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
  ended,
  action,
  setAction,
  onCancel,
  onEnrollment,
  onCodes,
}: {
  enrolled: boolean;
  /** The set-up ended without a new app: says why, until the form is sent again. */
  ended: Ended | null;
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
  const [recovery, setRecovery] = useState(false);
  const [error, setError] = useState<string | null>(
    ended
      ? `${ended === 'too-many' ? TOO_MANY_CODES : 'The time to set up the app is over, or your account changed meanwhile.'} No new app was set up here${enrolled ? '; a recovery code you gave for it is used up' : ''}. Start again.`
      : null,
  );
  const busy = startTotp.isPending || newCodes.isPending;
  const codeId = `${id}-${recovery ? 'recovery' : 'code'}`;

  const submit = async () => {
    const c = recovery ? code.trim() : cleanCode(code);
    if (!password) return setError('Enter your password.');
    if (enrolled && recovery && !c) return setError('Enter one of your recovery codes.');
    if (enrolled && !recovery && !isTotpCode(c)) return setError('Enter the 6 digits your app shows.');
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
        <>
          <Field
            id={codeId}
            label={recovery ? 'Recovery code' : 'Code'}
            help={
              recovery
                ? 'One of your recovery codes. It is used up at once, also when you do not finish.'
                : 'The 6-digit code from your authenticator app.'
            }
          >
            <Input
              key={codeId}
              {...fieldAria(codeId, null, true)}
              autoComplete={recovery ? 'off' : 'one-time-code'}
              inputMode={recovery ? 'text' : 'numeric'}
              autoCapitalize="off"
              spellCheck={false}
              mono
              value={code}
              onChange={(e) => setCode(e.target.value)}
            />
          </Field>
          <button
            type="button"
            onClick={() => {
              setRecovery((r) => !r);
              setCode('');
              setError(null);
            }}
            className="cursor-pointer text-xs font-medium text-accent-text underline-offset-2 hover:underline"
          >
            {recovery ? 'Use a code from your app' : 'Use a recovery code'}
          </button>
        </>
      )}
      <Problem text={error} />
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

function Problem({ text }: { text: string | null }) {
  if (!text) return null;
  return (
    <p
      role="alert"
      className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs text-rose-800 dark:bg-rose-500/10 dark:text-rose-300"
    >
      <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
      <span className="min-w-0">{text}</span>
    </p>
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
