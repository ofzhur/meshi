// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type {
  Account,
  AccountCreate,
  AccountList,
  AccountPatch,
  ActionRequest,
  ErrorBody,
  HostDetail,
  HostFilters,
  HostList,
  HostPatch,
  Info,
  OperationAnswer,
  ProviderType,
  Summary,
} from './types';

export const API_BASE = '/api/v1';

/** An error answer of the API, or a failure to reach it (status 0). */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  /** For 422: the problems by field ("name", "credentials.token"). */
  readonly fieldErrors: Record<string, string>;

  constructor(status: number, code: string, message: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.fieldErrors = status === 422 ? parseFieldErrors(message) : {};
  }
}

/** Says whether an error is the API's 401. */
export function isUnauthorized(err: unknown): boolean {
  return err instanceof ApiError && err.status === 401;
}

/** The message to show for any error. */
export function errorMessage(err: unknown): string {
  if (err instanceof Error) return err.message;
  return String(err);
}

/**
 * Splits a 422 message into problems by field. The API joins problems
 * with "; " and starts each with the field it is about:
 * "name: is required; credentials.token: is required for provider type
 * hetzner-cloud". A message that names no field gives {}.
 */
export function parseFieldErrors(message: string): Record<string, string> {
  const out: Record<string, string> = {};
  const parts = message.split(/;\s+(?=[A-Za-z][\w.-]*:\s)/);
  for (const part of parts) {
    const m = /^([A-Za-z][\w.-]*):\s+([\s\S]+)$/.exec(part.trim());
    if (!m) continue;
    const [, field, problem] = m as unknown as [string, string, string];
    out[field] = out[field] ? `${out[field]}; ${problem}` : problem;
  }
  return out;
}

/** The query string of a hosts list request (filters with values only). */
export function hostsQuery(filters: HostFilters): string {
  const p = new URLSearchParams();
  const one = (k: string, v: string | undefined) => {
    if (v && v.trim()) p.set(k, v.trim());
  };
  const list = (k: string, v: string[] | undefined) => {
    const vals = (v ?? []).filter(Boolean);
    if (vals.length) p.set(k, vals.join(','));
  };
  one('namespace', filters.namespace);
  one('account', filters.account);
  list('phase', filters.phase);
  list('provider', filters.provider);
  list('location', filters.location);
  list('power', filters.power);
  one('q', filters.q);
  one('selector', filters.selector);
  const s = p.toString();
  return s ? `?${s}` : '';
}

const seg = encodeURIComponent;

export interface ApiClientOptions {
  /** The bearer token; null sends none (for --auth-mode none). */
  token: string | null;
  /** Called on any 401 answer. */
  onUnauthorized?: () => void;
  baseUrl?: string;
  fetchImpl?: typeof fetch;
}

/** A typed client of the inventory API (docs/api.md). */
export class ApiClient {
  readonly token: string | null;
  readonly baseUrl: string;
  private readonly onUnauthorized: (() => void) | undefined;
  private readonly fetchImpl: typeof fetch;

  constructor(opts: ApiClientOptions) {
    this.token = opts.token;
    this.baseUrl = opts.baseUrl ?? API_BASE;
    this.onUnauthorized = opts.onUnauthorized;
    this.fetchImpl = opts.fetchImpl ?? ((input, init) => fetch(input, init));
  }

  /** The headers of every request: the token, when there is one. */
  authHeaders(): Record<string, string> {
    return this.token ? { Authorization: `Bearer ${this.token}` } : {};
  }

  async request<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
    const headers: Record<string, string> = { Accept: 'application/json', ...this.authHeaders() };
    const init: RequestInit = { method, headers, credentials: 'same-origin', cache: 'no-store' };
    if (signal) init.signal = signal;
    if (body !== undefined) {
      headers['Content-Type'] = 'application/json';
      init.body = JSON.stringify(body);
    }
    let res: Response;
    try {
      res = await this.fetchImpl(this.baseUrl + path, init);
    } catch (err) {
      if (err instanceof DOMException && err.name === 'AbortError') throw err;
      throw new ApiError(0, 'network', `cannot reach the meshi API: ${errorMessage(err)}`);
    }
    if (res.status === 204) return undefined as T;
    const text = await res.text();
    if (!res.ok) {
      const err = toApiError(res.status, res.statusText, text);
      if (res.status === 401) this.onUnauthorized?.();
      throw err;
    }
    if (!text) return undefined as T;
    try {
      return JSON.parse(text) as T;
    } catch {
      throw new ApiError(res.status, 'bad_response', `${method} ${path}: the answer is not JSON`);
    }
  }

  info(signal?: AbortSignal) {
    return this.request<Info>('GET', '/info', undefined, signal);
  }
  providerTypes(signal?: AbortSignal) {
    return this.request<ProviderType[]>('GET', '/provider-types', undefined, signal);
  }
  summary(namespace?: string, signal?: AbortSignal) {
    return this.request<Summary>('GET', `/summary${namespace ? `?namespace=${seg(namespace)}` : ''}`, undefined, signal);
  }

  listHosts(filters: HostFilters, signal?: AbortSignal) {
    return this.request<HostList>('GET', `/hosts${hostsQuery(filters)}`, undefined, signal);
  }
  getHost(namespace: string, name: string, signal?: AbortSignal) {
    return this.request<HostDetail>('GET', `/hosts/${seg(namespace)}/${seg(name)}`, undefined, signal);
  }
  patchHost(namespace: string, name: string, patch: HostPatch) {
    return this.request<HostDetail>('PATCH', `/hosts/${seg(namespace)}/${seg(name)}`, patch);
  }
  deleteHost(namespace: string, name: string) {
    return this.request<void>('DELETE', `/hosts/${seg(namespace)}/${seg(name)}`);
  }
  hostAction(namespace: string, name: string, action: ActionRequest) {
    return this.request<OperationAnswer>('POST', `/hosts/${seg(namespace)}/${seg(name)}/actions`, action);
  }

  listAccounts(namespace?: string, signal?: AbortSignal) {
    return this.request<AccountList>(
      'GET',
      `/accounts${namespace ? `?namespace=${seg(namespace)}` : ''}`,
      undefined,
      signal,
    );
  }
  getAccount(namespace: string, name: string, signal?: AbortSignal) {
    return this.request<Account>('GET', `/accounts/${seg(namespace)}/${seg(name)}`, undefined, signal);
  }
  createAccount(body: AccountCreate) {
    return this.request<Account>('POST', '/accounts', body);
  }
  patchAccount(namespace: string, name: string, patch: AccountPatch) {
    return this.request<Account>('PATCH', `/accounts/${seg(namespace)}/${seg(name)}`, patch);
  }
  deleteAccount(namespace: string, name: string) {
    return this.request<void>('DELETE', `/accounts/${seg(namespace)}/${seg(name)}`);
  }
  syncAccount(namespace: string, name: string) {
    return this.request<Account>('POST', `/accounts/${seg(namespace)}/${seg(name)}/sync`);
  }
}

/** Reads an error answer: the API's error object, else the status. */
export function toApiError(status: number, statusText: string, text: string): ApiError {
  try {
    const body = JSON.parse(text) as Partial<ErrorBody>;
    if (body.error && typeof body.error.message === 'string') {
      return new ApiError(status, body.error.code ?? 'error', body.error.message);
    }
  } catch {
    // Not JSON: a proxy's page, say.
  }
  const fallback = text.trim() && text.length < 200 && !text.includes('<') ? text.trim() : statusText || 'request failed';
  return new ApiError(status, status === 401 ? 'unauthorized' : 'error', `HTTP ${status}: ${fallback}`);
}
