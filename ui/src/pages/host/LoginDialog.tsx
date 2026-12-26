// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert, RefreshCw, TriangleAlert } from 'lucide-react';
import { Fragment, useEffect, useId, useRef, useState, type ReactNode } from 'react';
import { flushSync } from 'react-dom';
import { ApiError, errorMessage } from '../../api/client';
import { useAccounts, useHostAction, useRemoveHostLogin, useServerKey, useSetHostLogin } from '../../api/queries';
import type { HostDetail, LoginAuth } from '../../api/types';
import { CopyButton } from '../../components/CopyButton';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Checkbox, Field, Input, Textarea } from '../../components/ui/form';
import { Spinner } from '../../components/ui/Spinner';
import { useToast } from '../../components/ui/toast-context';
import { hostTitle } from '../../lib/host';
import { actionAfterLogin, keyTypeName } from '../../lib/login';
import { endsNewServer } from '../../lib/newServers';
import { ACTION_LABEL } from '../../lib/status';
import { inSight } from '../../lib/util';
import { mayBeInRescue, rescueUnknown } from '../../lib/waiting';
import { RadioRow, SecretInput } from '../accounts/fields';
import { checkLoginForm, keyViewOf, loginFormOf, loginInput, portOf, saveButton, type KeyView, type LoginForm } from './loginForm';

/** The fields that a problem can be about, as the API names them, in the order of the form. */
const FIELDS = ['user', 'port', 'password', 'sshPrivateKey'];

/**
 * Sets, changes or removes a host's own login, and has meshi log in with it
 * at once (canOperate: hosts.operate in the host's namespace; without it
 * the login is only stored). The server's host key is read as the dialog
 * opens, before anybody logs in: the button that saves is the consent to
 * the key above it, and a password goes to no other. What is typed is
 * nowhere but here, and gone with the dialog.
 */
export function LoginDialog({ host, canOperate, onClose }: { host: HostDetail; canOperate: boolean; onClose: () => void }) {
  const id = useId();
  const toast = useToast();
  const save = useSetHostLogin();
  const remove = useRemoveHostLogin();
  const act = useHostAction();
  const title = hostTitle(host);
  const [form, setForm] = useState<LoginForm>(() => loginFormOf(host.login));
  // The port whose host key is shown: the one in the field, once that is left.
  const [port, setPort] = useState(host.login?.port ?? 22);
  // The host key that was ticked although meshi knows another one.
  const [trusted, setTrusted] = useState('');
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [general, setGeneral] = useState<string | null>(null);
  const [removing, setRemoving] = useState(false);
  const removeRef = useRef<HTMLButtonElement>(null);
  // The host key that was on the screen when somebody agreed to it.
  const seen = useRef('');

  const accounts = useAccounts(host.namespace);
  const account = accounts.data?.items.find((a) => a.namespace === host.namespace && a.name === host.account);
  // Not read yet, the account is not in the way: the API has the last word.
  const noAccountKey = account !== undefined && !account.inspection?.sshKeySecret;
  const read = useServerKey(host.namespace, host.name, port);
  const view: KeyView = read.isFetching || read.isPending
    ? { state: 'reading' }
    : read.isError
      ? { state: 'unread', problem: errorMessage(read.error) }
      : keyViewOf(read.data);
  const shown = 'hostKey' in view ? view.hostKey : '';
  // The key somebody confirmed for the login that is there. It stays where
  // the server shows none now: left out, meshi would trust any key again.
  const confirmed = host.login?.hostKey ?? '';
  const button = saveButton(view, form.auth, shown !== '' && trusted === shown, canOperate);
  const busy = save.isPending || remove.isPending;

  const set = (patch: Partial<LoginForm>) => {
    setForm((f) => ({ ...f, ...patch }));
    setErrors((e) => Object.fromEntries(Object.entries(e).filter(([field]) => !(field in patch))));
  };
  /** Shows the problems at their fields, with the focus on the first. */
  const show = (problems: Record<string, string>) => {
    flushSync(() => setErrors(problems));
    const first = FIELDS.find((field) => field in problems);
    if (first) document.getElementById(`${id}-${first}`)?.focus();
  };
  /** Shows a refusal that is of no field: above the form, which may be scrolled away. */
  const refuse = (message: string) => {
    flushSync(() => setGeneral(message));
    document.getElementById(`${id}-general`)?.scrollIntoView?.({ block: 'nearest' });
  };
  /**
   * Whether the new key that is about to be trusted was on the screen, with
   * what is said of it: Enter in a field above it sends the form too. One
   * that was not is shown, and the next press agrees to it. Another key
   * than the known one has its tick for that.
   */
  const sawKey = (): boolean => {
    const key = document.getElementById(`${id}-key`);
    if (view.state !== 'new' || !key) return true;
    const saw = seen.current === shown || inSight(key);
    seen.current = shown;
    if (saw) return true;
    key.scrollIntoView?.({ block: 'center' });
    key.focus({ preventScroll: true });
    return false;
  };
  /** Reads the host key of the port in the field, where that is another one; says whether it does. */
  const readPort = (): boolean => {
    const typed = portOf(form.port);
    if (typed === null || typed === port) return false;
    setPort(typed);
    return true;
  };

  const submit = () => {
    // Enter in the port's field: the key below is not the one of that port.
    if (removing || busy || readPort()) return;
    const problems = checkLoginForm(form);
    show(problems);
    if (Object.keys(problems).length > 0 || button.off || !sawKey()) return;
    setGeneral(null);
    // The dialog closes once the login is stored, so what follows does not
    // hang on it.
    save.mutateAsync({ host, login: loginInput(form, view.state === 'unread' ? confirmed : shown) }).then(
      (saved) => {
        onClose();
        if (!button.logsIn) {
          toast.success('Login saved', title);
          return;
        }
        const action = actionAfterLogin(saved.acquisition);
        act.mutateAsync({ host, action }).then(
          () => toast.success('Login saved', `${title}: ${ACTION_LABEL[action]} requested, the operation runs in the background.`),
          (err: unknown) => toast.error(`The login is saved. ${ACTION_LABEL[action]} was refused: ${errorMessage(err)}`),
        );
      },
      (err: unknown) => {
        const refused = err instanceof ApiError ? err.fieldErrors : {};
        const elsewhere = Object.keys(refused).some((field) => !FIELDS.includes(field));
        show(refused);
        if (elsewhere || Object.keys(refused).length === 0) refuse(errorMessage(err));
      },
    );
  };

  const drop = () => {
    setGeneral(null);
    remove.mutateAsync(host).then(
      () => {
        toast.success('Login removed', title);
        onClose();
      },
      (err: unknown) => {
        // The button that had the focus goes with the question.
        flushSync(() => setRemoving(false));
        removeRef.current?.focus();
        refuse(errorMessage(err));
      },
    );
  };

  const stored = host.login?.auth === form.auth;
  return (
    <Dialog
      open
      onClose={onClose}
      busy={busy}
      title={
        <>
          Login for <bdi className="break-words">{title}</bdi>
        </>
      }
      description={
        <>
          <span className="block font-mono text-xs break-words">
            {host.account}, server {host.serverID}
          </span>
          <span className="mt-1 block">meshi logs in to this server with it. The account&apos;s SSH settings do not count for it then. {endsNewServer(host, 'login')}</span>
        </>
      }
      onSubmit={submit}
      scrolls="whole"
      footer={
        // The keys keep the two apart: Keep it is a new button then, and gets the focus.
        removing ? (
          <Fragment key="removing">
            <p className="mr-auto min-w-0 text-sm" id={`${id}-removes`} role="status">
              {account && !account.inspection
                ? 'meshi has nothing to log in with then: the account has no SSH settings.'
                : "meshi logs in with the account's SSH settings again."}
            </p>
            <Button
              autoFocus
              aria-describedby={`${id}-removes`}
              disabled={busy}
              onClick={() => {
                flushSync(() => setRemoving(false));
                removeRef.current?.focus();
              }}
            >
              Keep it
            </Button>
            <Button variant="danger" loading={remove.isPending} onClick={drop}>
              Remove
            </Button>
          </Fragment>
        ) : (
          <Fragment key="saving">
            {host.login && (
              <Button ref={removeRef} variant="ghost" className="mr-auto" disabled={busy} onClick={() => setRemoving(true)}>
                Remove this login
              </Button>
            )}
            <Button onClick={onClose} disabled={busy}>
              Cancel
            </Button>
            {/* A press agrees to the key that was there when it began. Leaving the port's field for the button
                has another key read, which may come up under the press: that is a new button then, which nobody
                has pressed, and the second press of a double click does not count either. */}
            <Button
              key={shown}
              type="submit"
              variant="primary"
              disabled={button.off}
              onClick={(e) => {
                if (e.detail > 1) e.preventDefault();
              }}
              loading={save.isPending}
              aria-describedby={button.reason ? `${id}-off` : shown ? `${id}-hostkey` : undefined}
            >
              {button.label}
            </Button>
          </Fragment>
        )
      }
    >
      <div className="grid gap-4" data-testid="login-dialog">
        {general && (
          <p
            id={`${id}-general`}
            role="alert"
            className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs break-words whitespace-pre-line text-rose-800 dark:bg-rose-500/10 dark:text-rose-300"
          >
            <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            <span className="min-w-0">{general}</span>
          </p>
        )}
        {mayBeInRescue(host) && (
          <p
            data-testid="login-waits"
            className="flex items-start gap-2 rounded-md bg-amber-50 px-3 py-2 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200"
          >
            <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            <span>
              {rescueUnknown(host)
                ? "The server may be in the rescue system: the host key it shows now may be that system's. This login is for its own system. Enter it only if you know that this one runs."
                : "The server is in the rescue system: the host key it shows now is that system's. This login is for its own system. Enter it once that runs again."}
            </span>
          </p>
        )}
        <div className="grid grid-cols-[1fr_6rem] gap-3">
          <Field id={`${id}-user`} label="User" error={errors.user}>
            <Input
              {...fieldAria(`${id}-user`, errors.user)}
              mono
              autoComplete="off"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              value={form.user}
              onChange={(e) => set({ user: e.target.value })}
            />
          </Field>
          <Field id={`${id}-port`} label="Port" error={errors.port}>
            <Input
              {...fieldAria(`${id}-port`, errors.port)}
              mono
              inputMode="numeric"
              autoComplete="off"
              value={form.port}
              onChange={(e) => set({ port: e.target.value })}
              onBlur={readPort}
            />
          </Field>
        </div>
        <div className="grid gap-1.5">
          <p className="text-xs font-medium" aria-hidden>
            Log in with
          </p>
          <RadioRow<LoginAuth>
            name={`${id}-auth`}
            label="Log in with"
            value={form.auth}
            onChange={(auth) => set({ auth })}
            options={[
              { value: 'Password', label: 'Password' },
              { value: 'Key', label: 'Private key' },
              { value: 'AccountKey', label: "The account's key", disabled: noAccountKey },
            ]}
          />
          {noAccountKey && <p className="text-xs text-muted">The account has no SSH key.</p>}
          {!noAccountKey && form.auth === 'AccountKey' && (
            <p className="text-xs text-muted">The server has to take the account&apos;s SSH key for this user.</p>
          )}
        </div>
        {form.auth === 'Password' && (
          <Field
            id={`${id}-password`}
            label="Password"
            error={errors.password}
            help={
              <>
                {stored && <Stored>Set. Type it again to change anything here.</Stored>}
                A password that must be changed at the first login does not work here: change it by hand first.
              </>
            }
          >
            <SecretInput
              id={`${id}-password`}
              value={form.password}
              onChange={(password) => set({ password })}
              error={errors.password}
              help
              focusFirst
            />
          </Field>
        )}
        {form.auth === 'Key' && (
          <Field
            id={`${id}-sshPrivateKey`}
            label="Private key"
            error={errors.sshPrivateKey}
            help={
              <>
                {stored && <Stored>Set. Paste it again to change anything here.</Stored>}
                Without a passphrase.
              </>
            }
          >
            <Textarea
              {...fieldAria(`${id}-sshPrivateKey`, errors.sshPrivateKey, true)}
              mono
              rows={4}
              autoComplete="off"
              autoCapitalize="none"
              autoCorrect="off"
              spellCheck={false}
              placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
              value={form.sshPrivateKey}
              onChange={(e) => set({ sshPrivateKey: e.target.value })}
              data-autofocus
            />
          </Field>
        )}
        <ServerKey
          id={id}
          view={view}
          auth={form.auth}
          confirmed={confirmed}
          trusted={shown !== '' && trusted === shown}
          onTrust={(on) => setTrusted(on ? shown : '')}
          onReadAgain={() => void read.refetch()}
          offReason={button.reason}
        />
      </div>
    </Dialog>
  );
}

/** That the login has a password or a key already: it is never shown, and not kept by a change. */
function Stored({ children }: { children: ReactNode }) {
  return <span className="mb-0.5 block font-medium text-fg">{children}</span>;
}

/** The host key the server shows, and what a person is to do about it. */
function ServerKey({
  id,
  view,
  auth,
  confirmed,
  trusted,
  onTrust,
  onReadAgain,
  offReason,
}: {
  id: string;
  view: KeyView;
  auth: LoginAuth;
  /** The key somebody confirmed for the login that is there; "" for none. */
  confirmed: string;
  trusted: boolean;
  onTrust: (on: boolean) => void;
  onReadAgain: () => void;
  offReason: string | undefined;
}) {
  const ref = useRef<HTMLElement>(null);
  // Another key has another button that saves: whoever pressed the one before had the focus on it.
  useEffect(() => {
    if (view.state !== 'reading' && document.activeElement === document.body) ref.current?.focus({ preventScroll: true });
  }, [view.state]);
  return (
    // As high while the key is read as with one: the buttons below stay where
    // somebody is about to press them, and not the page behind the dialog.
    <section
      ref={ref}
      id={`${id}-key`}
      tabIndex={-1}
      aria-labelledby={`${id}-keytitle`}
      className="min-h-38 min-w-0 rounded-lg border border-border bg-surface-2/40 p-3 text-xs outline-none sm:min-h-30.5"
      data-testid="server-key"
      data-state={view.state}
    >
      <h3 id={`${id}-keytitle`} className="font-medium">
        The server&apos;s host key, read now
      </h3>
      <div aria-live="polite" className="mt-1.5 space-y-2 text-muted">
        {view.state === 'reading' && (
          <p className="flex items-center gap-2">
            <Spinner className="size-3.5" />
            Reading the server&apos;s host key…
          </p>
        )}
        {view.state === 'unread' && (
          <>
            <p className="break-words text-fg">The key could not be read: {view.problem}.</p>
            <Button
              size="sm"
              icon={<RefreshCw className="size-3.5" />}
              onClick={() => {
                // The button goes while the key is read: the focus stays in the dialog.
                ref.current?.focus();
                onReadAgain();
              }}
            >
              Read again
            </Button>
            {offReason ? (
              <p id={`${id}-off`}>{offReason}.</p>
            ) : confirmed ? (
              <p>
                You can save the login without it. The key that was confirmed for this login stays, and meshi logs in to no other:{' '}
                <span className="font-mono break-all text-fg">{confirmed}</span>
              </p>
            ) : (
              <p>You can save the login without it. meshi then trusts the key it knows of this server, or else the first one it sees.</p>
            )}
          </>
        )}
        {'hostKey' in view && (
          <>
            <p id={`${id}-hostkey`} className="flex items-start gap-2 text-fg">
              <span className="shrink-0 font-medium">{keyTypeName(view.keyType)}</span>
              {/* Whole, in two lines where it has to be: people compare it. */}
              <span className="min-w-0 font-mono break-all">{view.hostKey}</span>
              <CopyButton value={view.hostKey} what="host key fingerprint" className="-mt-0.5" />
            </p>
            {view.state === 'new' && (
              <p>
                Nobody has confirmed this key yet. If you can see the server&apos;s key somewhere else, in its console for example,
                compare it now.{' '}
                {auth === 'Password' ? 'meshi sends the password to this key only.' : 'meshi logs in only to this key from now on.'}
              </p>
            )}
            {view.state === 'known' && <p>meshi knows this key.</p>}
            {view.state === 'changed' && (
              <>
                <p className="flex items-start gap-2 rounded-md bg-amber-50 px-2 py-1.5 text-amber-900 dark:bg-amber-500/10 dark:text-amber-200">
                  <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
                  <span className="min-w-0">
                    The server shows another key than meshi knows (<span className="font-mono break-all">{view.known}</span>). That is
                    right after a reinstall. If nobody reinstalled it, somebody may be in between.
                  </span>
                </p>
                <label className="flex cursor-pointer items-start gap-2 text-sm text-fg">
                  <Checkbox checked={trusted} onChange={(e) => onTrust(e.target.checked)} className="mt-0.5" />
                  <span>The server was reinstalled or replaced: trust this key</span>
                </label>
              </>
            )}
          </>
        )}
      </div>
    </section>
  );
}
