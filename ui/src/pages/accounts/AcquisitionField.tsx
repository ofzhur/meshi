// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useId } from 'react';
import { Checkbox } from '../../components/ui/form';

/**
 * Whether meshi examines the account's hosts before they are Available.
 * hasSSH: the account has, or gets with this form, settings to log in
 * with. wasOn: whether it is on as the form opens; left out for an account
 * that is not there yet. Turning it on says what becomes of the servers
 * that are there, turning it off what becomes of the hosts that wait.
 */
export function AcquisitionField({
  checked,
  onChange,
  hasSSH,
  wasOn,
  error,
}: {
  checked: boolean;
  onChange: (checked: boolean) => void;
  hasSSH: boolean;
  wasOn?: boolean;
  error?: string | undefined;
}) {
  const id = useId();
  return (
    <div className="flex items-start gap-2 text-sm">
      <Checkbox
        id={id}
        checked={checked}
        onChange={(e) => onChange(e.target.checked)}
        className="mt-0.5"
        aria-describedby={`${id}-help`}
      />
      <div>
        <label htmlFor={id} className="cursor-pointer font-medium">
          Acquire hosts before they are Available
        </label>
        <p id={`${id}-help`} className="text-xs text-muted" data-testid="acquisition-help">
          {!wasOn &&
            'Servers that are there now stay as they are, and meshi does not log in to them by itself: look at each one, then take it or leave it alone. '}
          {wasOn === false && 'Hosts that are Available when you turn this on stay Available; the others wait. '}
          meshi logs in to each {wasOn ? 'new server' : 'server that comes later'} by itself, whatever Inspect automatically says, and
          makes it Available only once it passes the checks.
          {checked && !hasSSH && ' Without SSH settings meshi cannot log in. Hosts wait until someone accepts them, or enters a login for each on its page.'}
          {!checked && wasOn && ' Turned off, the hosts that wait become Available, also those that failed or are ruled out. The records stay.'}
        </p>
        {error && (
          <p role="alert" className="text-xs text-rose-600 dark:text-rose-400">
            {error}
          </p>
        )}
      </div>
    </div>
  );
}
