// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useSyncExternalStore } from 'react';
import { PAGE_HEADER, type ApiClient } from '../../api/client';
import type { OpenRequest } from '../../terminal/protocol';
import type { Shell, ShellState } from '../../terminal/shell';
import type { Line, SSHHost, Target } from './lines';

/** One opening of a terminal: where it goes, and what the person agreed to. */
export interface Attempt {
  id: number;
  target: Target;
  request: OpenRequest;
  /** What the person has not read, since nothing was asked. */
  lines: Line[];
}

/** The address of a host's terminal, for a WebSocket. */
export function socketURL(client: ApiClient, host: Pick<SSHHost, 'namespace' | 'name'>): string {
  const path = `${client.baseUrl}/hosts/${encodeURIComponent(host.namespace)}/${encodeURIComponent(host.name)}/terminal`;
  const url = new URL(path, window.location.href);
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
  return url.href;
}

/** The value that goes with every request of this page on an http address: a WebSocket's handshake has no header for it. */
export function pageValue(client: ApiClient): string {
  return client.authHeaders('/hosts')[PAGE_HEADER] ?? '';
}

const never = () => () => undefined;
const nothing = () => null;

/** The state of a shell, anew with each change; null for none. */
export function useShellState(shell: Shell | null): ShellState | null {
  return useSyncExternalStore<ShellState | null>(shell?.subscribe ?? never, shell?.now ?? nothing);
}
