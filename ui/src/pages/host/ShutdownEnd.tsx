// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ExternalLink } from 'lucide-react';
import type { HostDetail, Operation } from '../../api/types';
import { useAuth } from '../../auth/auth-context';
import { isClaimed } from '../../lib/power';
import { isWatched, SHUTDOWN_HELP, shutdownEnd, type ShutdownEnd as End } from '../../lib/shutdown';
import { rescueRequired } from '../../lib/waiting';
import { RescueLook } from './DisksPanel';

const HEADINGS: Record<End, string> = {
  runs: 'The server did not shut down, and runs on.',
  again: 'The server shut down too late. Its own system runs again.',
  quiet: 'The server shut down too late. meshi started it from its disks, and it does not answer yet.',
  off: 'The server is off.',
  unsure: 'Nobody knows whether the server is off.',
  refused: 'The server was not asked to shut down, and runs on.',
};

const BY_HAND = 'Log in there and shut it down yourself, for example with systemctl poweroff. Refresh shows when the ISP says that it is off: then try again.';
const ALLOW = 'Or try again, and tick the box that allows a reset. What the server has not written yet is lost then.';

/** What a person does next. */
const ADVICE: Record<End, string[]> = {
  runs: [BY_HAND, ALLOW],
  again: [BY_HAND, ALLOW],
  quiet: ['If it stays silent, look at it at the ISP, for example in its console.', ALLOW],
  off: ['Try again: there is nothing to shut down now. Or switch it on, and its own system starts.'],
  unsure: ['Look at it at the ISP, for example in its console. If it is off, switch it on there: a reset does nothing to a server that is off at some ISPs.', ALLOW],
  refused: ['Stop what writes on it, such as a database. Then try again, and tick the box that allows a reset: what the server has not written yet is lost then.'],
};

/**
 * Below an acquisition through the rescue system for which the server did not
 * go off: what holds, and what to do. The button that tries again takes
 * hosts.operate and hosts.update, and has the server stay in the rescue system
 * where its account wants it there; a claimed host is not moved there. While meshi still watches the server, it says
 * that shutting it down now does not help.
 */
export function ShutdownEnd({ host, op }: { host: HostDetail; op: Operation }) {
  const { can } = useAuth();
  if (isWatched(op)) {
    return (
      <p className="basis-full font-medium text-fg" data-testid="shutdown-watched">
        Do not shut it down now: meshi starts it again. Wait until this has ended.
      </p>
    );
  }
  const end = shutdownEnd(op);
  // Somebody switched it on since: nothing of that holds any more.
  if (!end || (end === 'off' && host.power === 'on')) return null;
  const mayTry = host.phase !== 'Archived' && !isClaimed(host) && can('hosts.operate', host.namespace) && can('hosts.update', host.namespace);
  return (
    <div className="basis-full space-y-1.5" data-testid="shutdown-end" data-kind={end}>
      <p className="font-semibold text-fg" data-testid="shutdown-end-heading">
        {HEADINGS[end]}
      </p>
      <ul className="list-disc space-y-1 pl-4 text-fg">
        {ADVICE[end].map((advice) => (
          <li key={advice}>{advice}</li>
        ))}
      </ul>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
        {mayTry && <RescueLook host={host} label="Try again…" help="" inline makeReady={rescueRequired(host)} />}
        <a
          href={SHUTDOWN_HELP}
          target="_blank"
          rel="noreferrer"
          className="inline-flex items-center gap-1 text-xs font-medium text-accent-text hover:underline"
        >
          A server that does not shut down <ExternalLink className="size-3" aria-hidden />
        </a>
      </div>
    </div>
  );
}
