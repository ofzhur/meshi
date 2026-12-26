// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert } from 'lucide-react';
import { useId, useState } from 'react';
import { ApiError, errorMessage } from '../../api/client';
import { useHostAction } from '../../api/queries';
import type { HostDetail } from '../../api/types';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Field, Input } from '../../components/ui/form';
import { useToast } from '../../components/ui/toast-context';
import { acquisitionLabel, byteLength, checkAcceptNote, MAX_ACCEPT_NOTE } from '../../lib/acquisition';
import { hostTitle } from '../../lib/host';
import { endsNewServer } from '../../lib/newServers';
import { rescueRequired } from '../../lib/waiting';

/** What a host is after it was accepted: the rest of the sentence, and what else its account asks for. */
function becomes(host: HostDetail): string {
  if (!rescueRequired(host)) {
    return ': it becomes Available unless it is in maintenance, held, claimed or Missing, or its details were not read yet.';
  }
  const waits = '. That does not make it Available: its account says that it is only while its server waits in the rescue system';
  if (!host.ipv4) return `${waits}, and without an IPv4 address it cannot.`;
  return host.rescue?.state === 'Ready' ? `${waits}, with nothing to decide about its disks.` : `${waits}. Make it ready for an install then.`;
}

/** Asks why a host is taken as it is, and accepts it. */
export function AcceptDialog({ host, onClose }: { host: HostDetail; onClose: () => void }) {
  const id = useId();
  const toast = useToast();
  const accept = useHostAction();
  const [note, setNote] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [general, setGeneral] = useState<string | null>(null);
  const { state, message } = host.acquisition;

  const submit = () => {
    const problem = checkAcceptNote(note);
    setError(problem);
    setGeneral(null);
    if (problem) return;
    accept.mutate(
      { host, action: 'accept', params: { note: note.trim() } },
      {
        onSuccess: () => {
          toast.success('Accept requested', hostTitle(host));
          onClose();
        },
        onError: (err) => {
          const field = err instanceof ApiError && err.status === 422 ? err.fieldErrors['params.note'] : undefined;
          if (field) setError(field);
          else setGeneral(errorMessage(err));
        },
      },
    );
  };

  return (
    <Dialog
      open
      size="sm"
      onClose={onClose}
      busy={accept.isPending}
      title={`Accept ${hostTitle(host)}?`}
      description={`The host counts as acquired as it is, without an acquisition that went through${becomes(host)} Who accepted it and the note are recorded in the host's history and in the audit log. ${endsNewServer(host, 'accept')}`.trim()}
      onSubmit={submit}
      footer={
        <>
          <Button onClick={onClose} disabled={accept.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={accept.isPending}>
            Accept
          </Button>
        </>
      }
    >
      <div className="grid gap-4">
        {general && (
          <p role="alert" className="flex items-start gap-2 rounded-md bg-rose-50 px-3 py-2 text-xs text-rose-800 dark:bg-rose-500/10 dark:text-rose-300">
            <CircleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
            {general}
          </p>
        )}
        <p className="text-sm break-words" data-testid="accept-state">
          Now: {acquisitionLabel(state)}
          {message && <span className="text-muted">; {message}</span>}
        </p>
        <Field
          id={`${id}-note`}
          label="Note"
          required
          error={error}
          help={`Why the host is taken as it is; ${byteLength(note.trim())} of ${MAX_ACCEPT_NOTE} bytes.`}
        >
          <Input
            {...fieldAria(`${id}-note`, error, true)}
            autoComplete="off"
            placeholder="One disk is gone, good enough for tests"
            value={note}
            onChange={(e) => setNote(e.target.value)}
          />
        </Field>
      </div>
    </Dialog>
  );
}
