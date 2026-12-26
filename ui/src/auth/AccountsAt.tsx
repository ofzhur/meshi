// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { ExternalLink } from 'lucide-react';
import type { ReactNode } from 'react';
import { PROJECT_URL } from '../lib/project';
import { cn } from '../lib/util';
import { ownMachine } from './signin';

const GET_THERE = `${PROJECT_URL}/blob/main/docs/authentication.md#sign-in-over-http`;

const shown = (url: URL) => url.href.replace(/\/$/, '');

/**
 * The last lines of the sign-in page: what works at another address. alone says
 * that nothing stands above them on the card.
 */
export function Elsewhere({
  children,
  alone = false,
  'data-testid': testId,
}: {
  children: ReactNode;
  alone?: boolean;
  'data-testid'?: string;
}) {
  return (
    <p className={cn('text-sm text-muted', !alone && 'mt-5 border-t border-border pt-4')} data-testid={testId}>
      {children}
    </p>
  );
}

export function AddressLink({ url }: { url: URL }) {
  return (
    <a href={url.href} className="inline-flex items-center gap-1 font-medium text-accent-text hover:underline">
      {shown(url)}
      <ExternalLink className="size-3" aria-hidden />
    </a>
  );
}

/**
 * Where to sign in with an account when that does not work at this address:
 * url is publicURL. An http one names the computer it is opened on. Seen from
 * another one a link would lead to that one, where there is no meshi. Nobody is
 * signed in yet, so it says nothing of how this meshi runs, and names each way.
 */
export function AccountsAt({
  url,
  alone,
  pageHost = window.location.hostname,
}: {
  url: URL;
  alone?: boolean;
  pageHost?: string;
}) {
  if (!ownMachine(url.hostname)) {
    return (
      <Elsewhere alone={alone}>
        If you have an account, sign in at <AddressLink url={url} />
      </Elsewhere>
    );
  }
  if (ownMachine(pageHost)) {
    return (
      <Elsewhere alone={alone}>
        If you have an account, sign in at <AddressLink url={url} />. A tunnel or a port-forward has to have this port on your
        side.
      </Elsewhere>
    );
  }
  return (
    <Elsewhere alone={alone} data-testid="own-address">
      Accounts do not work at this address. They work at{' '}
      <span className="font-mono text-[0.9em] text-fg select-all">{shown(url)}</span> on the machine that runs meshi, or on
      your own computer through a tunnel; with Kubernetes, through a port-forward. Where meshi runs in a container, its port on
      that machine can be another one.{' '}
      <a href={GET_THERE} target="_blank" rel="noreferrer" className="font-medium text-accent-text hover:underline">
        How to get there
      </a>
    </Elsewhere>
  );
}
