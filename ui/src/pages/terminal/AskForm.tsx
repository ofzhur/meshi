// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { TriangleAlert } from 'lucide-react';
import { useEffect, useId, useRef, useState } from 'react';
import type { Account } from '../../api/types';
import { CopyButton } from '../../components/CopyButton';
import { Button } from '../../components/ui/Button';
import { fieldAria } from '../../components/ui/field';
import { Checkbox, Field, Input } from '../../components/ui/form';
import { claimedBy } from '../../lib/power';
import { HOST_KEY_COMMAND, readLogin } from '../../lib/ssh';
import type { OpenRequest } from '../../terminal/protocol';
import type { Said } from '../../terminal/said';
import { linesOf, loginWith, type SSHHost } from './lines';
import { useCode, type Proof } from './proof';
import { CodeField, ProofNote } from './ProofField';
import { AMBER } from './styles';

/** What the person agreed to: exactly what was on the screen. */
export type Agreed = Pick<OpenRequest, 'login' | 'looked' | 'confirm'>;

/**
 * Says where a terminal goes, and asks for what is missing: the host key where
 * nobody confirmed this login yet, the name of a server that is a cluster's, and
 * the second factor. Whoever ticks or types something does it for what stands
 * here: with another login, or another cluster, both begin anew. Give it a key
 * for that (askKey).
 */
export function AskForm({
  host,
  account,
  proof,
  note,
  another,
  onOpen,
}: {
  host: SSHHost;
  account: Account | undefined;
  proof: Proof;
  /** Why the last one did not open. */
  note: Said | null;
  /** This page showed another login before: then the key is asked about, whoever confirmed it. */
  another: boolean;
  onOpen: (agreed: Agreed) => Promise<void>;
}) {
  const { ssh } = host;
  const id = useId();
  const code = useCode(`${host.namespace}/${host.name}`, proof.over);
  const [looked, setLooked] = useState(false);
  const [name, setName] = useState('');
  const [missing, setMissing] = useState<{ key?: string; name?: string }>({});
  const [busy, setBusy] = useState(false);
  const nameRef = useRef<HTMLInputElement>(null);
  const claimed = host.consumer !== null;
  const mustLook = !ssh.lookedAt || another;
  const sameKey = readLogin(ssh.confirmedLogin ?? '')?.hostKey === ssh.hostKey;
  const lines = linesOf(host);
  const { way } = proof.now;
  const gone = useRef(false);
  useEffect(() => {
    gone.current = false;
    return () => {
      gone.current = true;
    };
  }, []);

  const submit = async () => {
    if (busy || code.busy) return;
    const key = mustLook && !looked ? "Compare the key, and say here that it is the server's." : undefined;
    const typed = claimed && name !== host.name ? `Type ${host.name}, as it stands above.` : undefined;
    setMissing({ key, name: typed });
    if (key) return document.getElementById(`${id}-key`)?.focus();
    if (typed) return nameRef.current?.focus();
    setBusy(true);
    try {
      if (way === 'code' && !(await code.prove())) return;
      if (!gone.current) await onOpen({ login: ssh.login, looked: mustLook, confirm: claimed ? name : '' });
    } finally {
      setBusy(false);
    }
  };

  const nothingElse = !mustLook && !claimed;
  return (
    <form
      noValidate
      className="space-y-4"
      data-testid="terminal-ask"
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
    >
      {note && (
        <p role="alert" className={AMBER} data-testid="terminal-note">
          <TriangleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
          <span className="min-w-0 break-words">
            <strong className="font-semibold">{note.what}</strong> {note.more}
          </span>
        </p>
      )}
      <div className="space-y-2 text-sm">
        <p data-testid="terminal-login">
          Logs in as <bdi className="font-mono font-semibold break-all">{ssh.user}</bdi> on <span className="font-mono">{ssh.address}</span>, port{' '}
          {ssh.port}, {loginWith(host, account)}.
        </p>
        {lines.map((l) => (
          <p key={l.key} className={l.weighs ? AMBER : 'text-muted'} data-testid={`line-${l.key}`}>
            {l.weighs && <TriangleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />}
            <span className="min-w-0 break-words">{l.text}</span>
          </p>
        ))}
      </div>

      {mustLook ? (
        <fieldset className="min-w-0 space-y-2 rounded-lg border border-border px-3 pt-1 pb-3 text-sm" data-testid="terminal-key">
          <legend className="px-1 text-xs font-medium">Host key</legend>
          <p className="flex items-start gap-2">
            {/* Whole, in two lines where it has to be: people compare it. */}
            <span className="min-w-0 font-mono text-[0.8125rem] break-all">{ssh.hostKey}</span>
            <CopyButton value={ssh.hostKey} what="host key fingerprint" />
          </p>
          <p className="text-muted">
            {another
              ? 'This page showed another login before.'
              : sameKey
                ? 'The last terminal had this key too, with another user or port.'
                : 'Nobody has opened a terminal with this key yet.'}{' '}
            meshi recorded it at a login or an install, and that does not say whose it is. One of the lines of this command has to be the
            same, for example in the ISP&apos;s console:
          </p>
          <p className="flex items-start gap-2 rounded-md bg-surface-2 px-2 py-1.5">
            <code className="min-w-0 font-mono text-xs break-words">{HOST_KEY_COMMAND}</code>
            <CopyButton value={HOST_KEY_COMMAND} what="command that shows the host keys" />
          </p>
          <label className="flex cursor-pointer items-start gap-2">
            <Checkbox
              id={`${id}-key`}
              checked={looked}
              aria-invalid={missing.key ? true : undefined}
              aria-describedby={missing.key ? `${id}-key-error` : undefined}
              onChange={(e) => setLooked(e.target.checked)}
              className="mt-0.5"
            />
            <span>This is the server&apos;s key</span>
          </label>
          {missing.key && !looked && (
            <p id={`${id}-key-error`} role="alert" className="text-xs text-rose-600 dark:text-rose-400">
              {missing.key}
            </p>
          )}
        </fieldset>
      ) : (
        <p className="text-xs text-muted">
          Host key <span className="font-mono break-all">{ssh.hostKey}</span>, confirmed at an earlier terminal.
        </p>
      )}

      {claimed && (
        <div className="space-y-2">
          <p className={AMBER} data-testid="line-claimed">
            <TriangleAlert className="mt-0.5 size-4 shrink-0" aria-hidden />
            <span className="min-w-0 break-words">This host is claimed by {claimedBy(host)}: what is on it is the cluster&apos;s.</span>
          </p>
          <Field
            id={`${id}-name`}
            label={
              <>
                Type the host&apos;s object name <span className="font-mono font-semibold select-all">{host.name}</span>
              </>
            }
            error={name === host.name ? null : missing.name}
          >
            <Input
              {...fieldAria(`${id}-name`, name === host.name ? null : missing.name)}
              ref={nameRef}
              mono
              autoComplete="off"
              autoCapitalize="off"
              spellCheck={false}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
          </Field>
        </div>
      )}

      {way === 'code' && <CodeField code={code} autoFocus={nothingElse} />}
      <ProofNote proof={proof} />

      {(way === 'code' || way === 'ticket') && (
        <Button type="submit" variant="primary" loading={busy || code.busy}>
          Open
        </Button>
      )}
      <p className="text-xs text-muted">
        Long work belongs in <code className="font-mono">tmux</code>: a shell ends with its terminal. meshi asks for no code and no
        password inside the terminal.
      </p>
    </form>
  );
}
