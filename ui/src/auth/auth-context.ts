// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { createContext, useContext } from 'react';
import type { ApiClient } from '../api/client';
import type { Info } from '../api/types';

export const TOKEN_KEY = 'meshi.token';

export interface AuthValue {
  client: ApiClient;
  info: Info;
  /** The token in use; null with --auth-mode none. */
  token: string | null;
  /** Viewers may only look. */
  readOnly: boolean;
  signOut: () => void;
  /**
   * The API answered 401 to something that sent this token (such as the
   * event stream): signs out saying why, unless another token is in use
   * by now.
   */
  sessionEnded: () => void;
}

export const AuthContext = createContext<AuthValue | null>(null);

export function useAuth(): AuthValue {
  const v = useContext(AuthContext);
  if (!v) throw new Error('useAuth outside of AuthProvider');
  return v;
}

export function useApi(): ApiClient {
  return useAuth().client;
}

/** The stored token, if any. */
export function storedToken(): string | null {
  try {
    return window.sessionStorage.getItem(TOKEN_KEY);
  } catch {
    return null;
  }
}

export function storeToken(token: string | null): void {
  try {
    if (token) window.sessionStorage.setItem(TOKEN_KEY, token);
    else window.sessionStorage.removeItem(TOKEN_KEY);
  } catch {
    // Storage is off: the token lasts until the page reloads.
  }
}
