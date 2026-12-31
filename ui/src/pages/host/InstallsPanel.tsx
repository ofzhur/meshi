// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ExternalLink } from 'lucide-react';
import { useState } from 'react';
import type { HostDetail, HostInstall } from '../../api/types';
import { RelativeTime } from '../../components/RelativeTime';
import { Badge } from '../../components/ui/Badge';
import { Button } from '../../components/ui/Button';
import { Panel } from '../../components/ui/misc';
import { plural } from '../../lib/format';
import { holderText } from '../../lib/hold';
import { isTalos, latestInstall } from '../../lib/install';
import { TALOS_DOCS } from '../../lib/profiles';
import { ptrOf, sameName } from '../../lib/rdns';
import { ReverseDNSDialog } from './ReverseDNSDialog';

const STATE_TONE = { Running: 'info', Succeeded: 'success', Failed: 'danger' } as const;

/**
 * The operating systems meshi installed on the host, newest first, with
 * what the server and the installer named in a <bdi> each, and after one
 * that ended well with a host name that has a dot, the offer to point the
 * server's IPv4 reverse DNS at it (canSetRDNS: hosts.operate and
 * hosts.update, and an account whose provider sets reverse DNS). A host
 * without installs shows nothing.
 */
export function InstallsPanel({ host, canSetRDNS }: { host: HostDetail; canSetRDNS: boolean }) {
  const [pointing, setPointing] = useState(false);
  const installs = host.installs;
  if (installs.length === 0) return null;
  const latest = latestInstall(host);
  const ptr = host.ipv4 ? ptrOf(host, host.ipv4) : undefined;
  const offer =
    canSetRDNS &&
    !!host.ipv4 &&
    latest?.state === 'Succeeded' &&
    latest.hostname.includes('.') &&
    !(ptr?.name && sameName(ptr.name, latest.hostname));
  return (
    <Panel title="Installs" data-testid="installs-panel">
      {offer && latest && (
        <div className="mb-3 flex flex-wrap items-center justify-between gap-2 rounded-md bg-accent-soft/50 px-3 py-2 text-sm" data-testid="installs-rdns">
          <span className="min-w-0 wrap-anywhere">The new system is called {latest.hostname}.</span>
          <Button size="sm" className="max-w-full" onClick={() => setPointing(true)}>
            <span className="truncate">
              Point {host.ipv4}&apos;s reverse DNS to {latest.hostname}…
            </span>
          </Button>
        </div>
      )}
      <ol className="space-y-3" aria-label="Installs, newest first">
        {[...installs].reverse().map((i) => (
          <Install key={i.operationID} install={i} />
        ))}
      </ol>
      {pointing && latest && <ReverseDNSDialog host={host} address={host.ipv4} name={latest.hostname} onClose={() => setPointing(false)} />}
    </Panel>
  );
}

function Install({ install: i }: { install: HostInstall }) {
  return (
    <li className="space-y-1 text-sm" data-testid="install-entry" data-state={i.state}>
      <div className="flex flex-wrap items-baseline justify-between gap-x-3">
        <span className="flex flex-wrap items-center gap-2">
          <span className="font-medium">{i.system ? <bdi>{i.system}</bdi> : <span className="font-mono">{i.profile}</span>}</span>
          <Badge tone={STATE_TONE[i.state]}>{i.state === 'Running' ? 'installing' : i.state === 'Succeeded' ? 'installed' : 'failed'}</Badge>
        </span>
        <RelativeTime time={i.finishedAt ?? i.startedAt} className="text-xs text-muted" />
      </div>
      <dl className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 text-xs">
        <dt className="text-muted">Profile</dt>
        <dd className="font-mono break-all">
          {i.profileSource}/{i.profile}
        </dd>
        <dt className="text-muted">Host name</dt>
        <dd className="font-mono break-all">{i.hostname}</dd>
        {i.admin && (
          <>
            <dt className="text-muted">Administrator</dt>
            <dd className="font-mono break-all">
              <bdi>{i.admin}</bdi>
            </dd>
          </>
        )}
        {(i.rescueVersion || i.imageVersion) && (
          <>
            <dt className="text-muted">Versions</dt>
            <dd className="break-all">
              {i.rescueVersion && (
                <>
                  rescue system <bdi>{i.rescueVersion}</bdi>
                </>
              )}
              {i.rescueVersion && i.imageVersion && ', '}
              {i.imageVersion && (
                <>
                  image <bdi>{i.imageVersion}</bdi>
                </>
              )}
            </dd>
          </>
        )}
        {i.way === 'keep' && (
          <>
            <dt className="text-muted">Data kept</dt>
            <dd className="break-all" data-testid="install-kept">
              {plural(i.kept, 'volume')}
              {i.keptRoot && (
                <>
                  , and the old system&apos;s files in <bdi className="font-mono">{i.keptRoot}</bdi>
                </>
              )}
            </dd>
          </>
        )}
        <dt className="text-muted">By</dt>
        <dd className="break-all">{holderText(i.by)}</dd>
      </dl>
      {i.message && (
        <p className={i.state === 'Failed' ? 'text-xs break-words text-rose-700 dark:text-rose-300' : 'text-xs break-words text-muted'}>
          <bdi>{i.message}</bdi>
        </p>
      )}
      {isTalos(i.system) && (
        <a href={TALOS_DOCS} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-xs font-medium text-accent-text hover:underline">
          How to go on with talosctl <ExternalLink className="size-3" aria-hidden />
        </a>
      )}
    </li>
  );
}
