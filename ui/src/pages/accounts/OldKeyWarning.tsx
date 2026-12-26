// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { TriangleAlert } from 'lucide-react';
import type { Host } from '../../api/types';
import { plural } from '../../lib/format';
import { hostTitle } from '../../lib/host';
import type { OldKeyServers } from './oldKeyServers';

/**
 * What another key of the account means for its servers in the rescue system;
 * nothing without one. A key that somebody gives may be the one that a server was
 * started with, which nobody knows here: the words fit both then.
 */
export function OldKeyWarning({ servers: { there, maybe }, given = false }: { servers: OldKeyServers; given?: boolean }) {
  if (there.length + maybe.length === 0) return null;
  const one = there.length + maybe.length === 1;
  const itsKey = (n: number) => (given ? `the key that ${n === 1 ? 'it was' : 'they were'} started with` : 'the old key');
  return (
    <div
      data-testid="old-key-opens"
      className="flex items-start gap-1.5 rounded-md bg-amber-50 px-2 py-1.5 text-xs text-amber-900 dark:bg-amber-500/10 dark:text-amber-200"
    >
      <TriangleAlert className="mt-0.5 size-3.5 shrink-0" aria-hidden />
      <div className="min-w-0 space-y-1 wrap-anywhere">
        {there.length > 0 && (
          <p>
            {plural(there.length, 'server')} {there.length === 1 ? 'is' : 'are'} in the rescue system: {names(there)}.{' '}
            {there.length === 1 ? 'It goes' : 'They go'} on letting {itsKey(there.length)} in as root until {there.length === 1 ? 'it restarts' : 'they restart'}.
          </p>
        )}
        {maybe.length > 0 && (
          <p>
            {plural(maybe.length, 'server')} may be in the rescue system, and {maybe.length === 1 ? 'lets' : 'let'} {itsKey(maybe.length)} in then:{' '}
            {names(maybe)}.
          </p>
        )}
        <p>
          {given ? 'If that is another key than the new one, and somebody else may have it' : 'If somebody else may have that key'}, start {one ? 'this server' : 'these servers'} from {one ? 'its' : 'their'} disks, or move {one ? 'it' : 'them'} to the rescue system again after this.
        </p>
      </div>
    </div>
  );
}

function names(hosts: Host[]): string {
  const shown = hosts.slice(0, 8).map(hostTitle).join(', ');
  return hosts.length > 8 ? `${shown} and ${hosts.length - 8} more` : shown;
}
