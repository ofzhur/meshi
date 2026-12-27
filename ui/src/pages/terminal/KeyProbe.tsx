// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useEffect, useRef } from 'react';
import { Spinner } from '../../components/ui/Spinner';
import { Connection } from '../../terminal/connection';
import { endOf, type End } from '../../terminal/protocol';

/**
 * Asks meshi why there is no terminal for a server whose host key it does not
 * know: it looks what takes SSH there, logs in nowhere, and needs no second
 * factor for it.
 */
export function KeyProbe({ url, page, port, onEnd }: { url: string; page: string; port: number; onEnd: (end: End) => void }) {
  const latest = useRef(onEnd);
  useEffect(() => {
    latest.current = onEnd;
  });
  useEffect(() => {
    let gone = false;
    const connection = new Connection({
      url,
      request: { login: '', looked: false, confirm: '', ticket: '', page },
      size: { cols: 80, rows: 24 },
      // Nothing opens without a login: a meshi that did it all the same would open one that nobody asked for.
      onOpened: () => connection.close(endOf('closed')),
      onOutput: (_data, drawn) => drawn(),
      onNotExtended: () => undefined,
      onEnd: (end) => {
        if (!gone) latest.current(end);
      },
    });
    return () => {
      gone = true;
      connection.close(endOf('closed'));
    };
  }, [url, page]);
  return (
    <p role="status" className="flex items-center gap-2 text-sm text-muted">
      <Spinner className="size-3.5" /> meshi knows no host key of this server yet, and asks port {port} for it…
    </p>
  );
}
