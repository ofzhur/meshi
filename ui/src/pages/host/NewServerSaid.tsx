// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type { HostDetail } from '../../api/types';
import { movesNewServer, newServerOff, newServerWaits } from '../../lib/newServers';
import { moveWaitsFor, placeInLine } from '../../lib/waiting';

/** What the panel Rescue system says of a new server that meshi moves there by itself: before it asks for that, and since. */
export function NewServerSaid({ host, canCancel }: { host: HostDetail; canCancel: boolean }) {
  const waits = newServerWaits(host);
  const place = placeInLine(host);
  const waitsFor = moveWaitsFor(host);
  if (newServerOff(host)) {
    return (
      <>
        <p data-testid="rescue-said">A new server, but off.</p>
        <p className="text-muted" data-testid="rescue-new-server">
          Switch it on at the ISP: meshi then looks whether it is new, and moves it there by itself. Or make it ready yourself. Switched on
          here, it is yours, and meshi leaves it to you.
        </p>
      </>
    );
  }
  if (!movesNewServer(host)) {
    return (
      <>
        <p data-testid="rescue-said">A new server: meshi moves it there by itself.</p>
        <p className="text-muted" data-testid="rescue-new-server">
          First it has to prove that it is new. meshi logs in with the account&apos;s key and looks: the server&apos;s system is younger than
          the last listing without it, nobody has used it, and there is nothing else on its disks. Else it waits for you.
        </p>
      </>
    );
  }
  return (
    <>
      <p data-testid="rescue-said">
        A new server: {waits ? `meshi moves it there by itself${place && `: ${place}`}` : 'meshi restarts it into the rescue system now'}.
      </p>
      <p className="text-muted" data-testid="rescue-new-server">
        {waitsFor && `It waits for its turn: ${waitsFor}. `}
        meshi asks its fresh system to shut down, and never resets it. If it does not shut down, it runs on, and you decide.
        {waits && canCancel && ' Cancel… in the line of the last operation has it run on, too.'}
      </p>
    </>
  );
}
