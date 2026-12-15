// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { CircleAlert } from 'lucide-react';
import { useId, useState } from 'react';
import { ApiError, errorMessage } from '../../api/client';
import { usePatchHost } from '../../api/queries';
import type { HostDetail, HostPatch } from '../../api/types';
import { Button } from '../../components/ui/Button';
import { Dialog } from '../../components/ui/Dialog';
import { fieldAria } from '../../components/ui/field';
import { Field, Input } from '../../components/ui/form';
import { useToast } from '../../components/ui/toast-context';
import { formatDate, isDate, todayDate } from '../../lib/format';
import { hostTitle } from '../../lib/host';
import { firstSeenDate } from '../../lib/price';

/**
 * Sets the date a host's server came to you, which wins over the day
 * meshi first saw it, or removes it.
 */
export function SinceDialog({ host, onClose }: { host: HostDetail; onClose: () => void }) {
  const id = useId();
  const toast = useToast();
  const patch = usePatchHost();
  const yours = host.sinceSource === 'manual';
  const first = firstSeenDate(host);
  const today = todayDate();
  const [date, setDate] = useState(host.since ?? '');
  const [error, setError] = useState<string | null>(null);
  const [general, setGeneral] = useState<string | null>(null);

  const send = (body: HostPatch, done: string) => {
    setGeneral(null);
    patch.mutate(
      { host, patch: body },
      {
        onSuccess: () => {
          toast.success(done, hostTitle(host));
          onClose();
        },
        onError: (err) => {
          const problem = err instanceof ApiError && err.status === 422 ? err.fieldErrors.since : undefined;
          if (problem) setError(problem);
          else setGeneral(errorMessage(err));
        },
      },
    );
  };

  const submit = () => {
    const d = date.trim();
    const problem = d === '' ? 'Enter a date' : !isDate(d) ? 'A date, YYYY-MM-DD' : d > today ? 'Not after today' : null;
    setError(problem);
    if (problem) return;
    // Saving the date as it is would make first seen yours.
    if (d === host.since) {
      onClose();
      return;
    }
    send({ since: d }, 'Date saved');
  };

  return (
    <Dialog
      open
      size="sm"
      onClose={onClose}
      busy={patch.isPending}
      title={`When ${hostTitle(host)} came to you`}
      description="The day the server came to you, as your order or contract says. It wins over the day meshi first saw it."
      onSubmit={submit}
      footer={
        <>
          {yours && (
            <Button
              variant="ghost"
              className="mr-auto"
              disabled={patch.isPending}
              onClick={() => send({ since: null }, first ? 'Back to first seen' : 'Date removed')}
            >
              {first ? 'Use first seen' : 'Remove your date'}
            </Button>
          )}
          <Button onClick={onClose} disabled={patch.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={patch.isPending}>
            Save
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
        <Field
          id={`${id}-date`}
          label="Date"
          error={error}
          help={first ? `meshi first saw it on ${formatDate(first)} (UTC).` : 'meshi has not seen it in a listing yet.'}
        >
          <Input
            {...fieldAria(`${id}-date`, error, true)}
            type="date"
            className="w-44"
            max={today}
            value={date}
            onChange={(e) => setDate(e.target.value)}
          />
        </Field>
      </div>
    </Dialog>
  );
}
