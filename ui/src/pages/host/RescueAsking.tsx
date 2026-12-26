// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { useState, type ReactNode } from 'react';
import type { HostDetail } from '../../api/types';
import { RescueDialog } from './RescueDialog';
import { RescueAskingContext, type RescueAsked } from './rescue-asking';

/**
 * Holds the dialog of a move to the rescue system above the panels whose buttons
 * open it. What the host says may take such a button away while somebody answers:
 * with the first decision about its disks there is no "nobody looked" any more. The
 * dialog has to stay, and say that its move was refused.
 */
export function RescueAsking({ host, children }: { host: HostDetail; children: ReactNode }) {
  const [asked, setAsked] = useState<RescueAsked | null>(null);
  return (
    <RescueAskingContext value={setAsked}>
      {children}
      {asked && <RescueDialog host={host} makeReady={asked.makeReady} onClose={() => setAsked(null)} onRequested={asked.onRequested} />}
    </RescueAskingContext>
  );
}
