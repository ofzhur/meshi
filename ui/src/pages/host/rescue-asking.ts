// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { createContext, useContext } from 'react';
import type { RescueThen } from '../../lib/waiting';

/** What a button of the host's page opens the dialog of a move to the rescue system with (RescueDialog.tsx). */
export interface RescueAsked {
  makeReady: boolean;
  onRequested: (then: RescueThen) => void;
}

export const RescueAskingContext = createContext<((asked: RescueAsked) => void) | null>(null);

/** Opens that dialog (RescueAsking.tsx). */
export function useRescueAsking(): (asked: RescueAsked) => void {
  const ask = useContext(RescueAskingContext);
  if (!ask) throw new Error('useRescueAsking outside of RescueAsking');
  return ask;
}
