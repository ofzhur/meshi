// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { createContext } from 'react';

export interface MenuContextValue {
  close: () => void;
}

export const MenuContext = createContext<MenuContextValue>({ close: () => undefined });
