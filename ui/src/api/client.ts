// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import type {
  Account,
  AccountCreate,
  AccountList,
  AccountPatch,
  ActionRequest,
  AuthMethods,
  DiskDecisionRequest,
  DiskPlan,
  DiskPlanRequest,
  EnrollmentConfirmed,
  ErrorBody,
  FactorProof,
  FactorTicket,
  HostDetail,
  HostDisks,
  HostFilters,
  HostKeyAnswer,
  HostList,
  HostLoginInput,
  HostPatch,
  Info,
  InstallCheck,
  LogoutAnswer,
  MfaAnswer,
  OperationAnswer,
  OSProfile,
  OSProfileCatalogue,
  OSProfileCreate,
  OSProfileList,
  PasswordChange,
  PolicyViolation,
  ProviderType,
  PublishedProfileFile,
  RecoveryCodes,
  Session,
  SessionList,
  SignInStep,
  Summary,
  TotpEnrollment,
} from './types';

export const API_BASE = '/api/v1';

/**
 * The header every request carries. meshi refuses unsafe requests without
 * it (403 csrf_header_missing) unless they send a bearer token: a page of
 * another site cannot add a header without a CORS preflight, which meshi
 * never answers.
 */
export const CSRF_HEADER = 'X-Meshi-CSRF';

/**
 * The header with the page value of a local user's session on an http
 * address: meshi gives it with the answer that sets the cookie, and wants it
 * with every request (docs/security.md).
 */
export const PAGE_HEADER = 'X-Meshi-Page';

/**
 * The header with the ticket that says the person proved their second factor
 * in the last minutes. meshi wants it for what lets somebody in or gives a
 * right (docs/security.md).
 */
export const FACTOR_HEADER = 'X-Meshi-Factor';

/** How a person proves their second factor again: the reason of a 403 second_factor_required. */
export type FactorWay = 'code' | 'sign_in';

/** Keeps the ticket of the tab, and asks the person for one (auth/factor.ts). */
export interface FactorKeeper {
  /** The ticket to send; null for none. */
  ticket: () => string | null;
  /** Keeps the ticket meshi gave. */
  keep: (t: FactorTicket) => void;
  /**
   * meshi refused a request for want of a ticket, or refused the one sent: gets
   * one, from another tab or from the person. True when the request goes again;
   * false when the person declines.
   */
  proveFor: (method: string, path: string, way: FactorWay, sent: string | null) => Promise<boolean>;
}

/** Keeps the page value of the tab (auth/page.ts). */
export interface PageValueKeeper {
  /** The value to send with a request for path; null for none. */
  valueFor: (path: string) => string | null;
  /** Keeps the value that came with the answer to a request for path. */
  keep: (path: string, value: string, answer: unknown) => void;
  /** meshi refused the value sent, or none was sent: one that another tab knows, null when there is none. */
  another: (path: string, refused: string | null) => Promise<string | null>;
}

/** What an error answer says beyond its code and message. */
export interface ApiErrorDetails {
  reason?: string;
  permission?: string;
  namespace?: string;
  rules?: PolicyViolation[];
  retryAfter?: number | null;
}

/** An error answer of the API, or a failure to reach it (status 0). */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  /** For 422: the problems by field ("name", "credentials.token"). */
  readonly fieldErrors: Record<string, string>;
  /** For 401 session_ended: why the session ended (idle, absolute, …); "" otherwise. */
  readonly reason: string;
  /** For 403 forbidden: the permission and the namespace the request lacked; "" otherwise. */
  readonly permission: string;
  readonly namespace: string;
  /** For 422 password_policy: the rules the new password breaks. */
  readonly rules: PolicyViolation[];
  /** For 429 and 503: the seconds Retry-After asks to wait; null without the header. */
  readonly retryAfter: number | null;

  constructor(status: number, code: string, message: string, details: ApiErrorDetails = {}) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.fieldErrors = status === 422 ? parseFieldErrors(message) : {};
    this.reason = details.reason ?? '';
    this.permission = details.permission ?? '';
    this.namespace = details.namespace ?? '';
    this.rules = details.rules ?? [];
    this.retryAfter = details.retryAfter ?? null;
  }
}

/** Says whether an error is the API's 401. */
export function isUnauthorized(err: unknown): boolean {
  return err instanceof ApiError && err.status === 401;
}

/**
 * Codes of 401 answers to a sign-in attempt: they are about the password,
 * code or token in the request's body, not about the session the request
 * came with.
 */
const SIGN_IN_REFUSALS = new Set(['invalid_credentials', 'user_disabled', 'user_inactive']);

/**
 * Says whether an error means the request's own credentials no longer
 * hold: a 401 that is not the refusal of a password, code or token sent
 * in the body.
 */
export function endsSession(err: unknown): boolean {
  return isUnauthorized(err) && !SIGN_IN_REFUSALS.has((err as ApiError).code);
}

/**
 * Says whether an error is a 503 auth_unavailable: meshi cannot check
 * sign-ins right now (its secret store does not answer). The session
 * stays; the request may be tried again after Retry-After.
 */
export function isAuthUnavailable(err: unknown): boolean {
  return err instanceof ApiError && err.status === 503 && err.code === 'auth_unavailable';
}

/** How long to wait before trying again after err: its Retry-After, else fallbackMs; at most five minutes. */
export function retryAfterMs(err: unknown, fallbackMs = 30_000): number {
  const s = err instanceof ApiError ? err.retryAfter : null;
  const ms = s === null ? fallbackMs : s * 1000;
  return Math.min(Math.max(ms, 1000), 300_000);
}

/** Reads a Retry-After header in seconds or as an HTTP date; null when absent or unreadable. */
export function parseRetryAfter(value: string | null, now: number = Date.now()): number | null {
  if (!value) return null;
  const v = value.trim();
  if (/^\d+$/.test(v)) return Number(v);
  const at = Date.parse(v);
  if (Number.isNaN(at)) return null;
  return Math.max(0, Math.ceil((at - now) / 1000));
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
  list('acquisition', filters.acquisition);
  list('disks', filters.disks);
  list('rescue', filters.rescue);
  one('q', filters.q);
  one('selector', filters.selector);
  const s = p.toString();
  return s ? `?${s}` : '';
}

const seg = encodeURIComponent;

export interface ApiClientOptions {
  /**
   * The bearer token; null sends none: the session cookie is the
   * credential then, or nothing in --auth-mode none.
   */
  token: string | null;
  /** Called on a 401 answer that ends the session (see endsSession), with the error. */
  onUnauthorized?: (err: ApiError) => void;
  /** Called on a 503 auth_unavailable answer: the session stays. */
  onUnavailable?: (err: ApiError) => void;
  /** Called on every answer that is not an error. */
  onAnswer?: () => void;
  /** Where the page value of the session cookie is; without it none is sent. */
  page?: PageValueKeeper;
  /** Where the ticket of the second factor is; without it none is sent, and nobody is asked. */
  factor?: FactorKeeper;
  baseUrl?: string;
  fetchImpl?: typeof fetch;
}

/**
 * A typed client of the inventory API (docs/api.md). It sends the
 * session cookie of meshi's own origin with every request (credentials
 * same-origin), the bearer token when it has one, and the CSRF header.
 */
export class ApiClient {
  readonly token: string | null;
  readonly baseUrl: string;
  private readonly onUnauthorized: ((err: ApiError) => void) | undefined;
  private readonly onUnavailable: ((err: ApiError) => void) | undefined;
  private readonly onAnswer: (() => void) | undefined;
  private readonly page: PageValueKeeper | undefined;
  private readonly factor: FactorKeeper | undefined;
  private readonly fetchImpl: typeof fetch;

  constructor(opts: ApiClientOptions) {
    this.token = opts.token;
    this.baseUrl = opts.baseUrl ?? API_BASE;
    this.onUnauthorized = opts.onUnauthorized;
    this.onUnavailable = opts.onUnavailable;
    this.onAnswer = opts.onAnswer;
    this.page = opts.page;
    this.factor = opts.factor;
    this.fetchImpl = opts.fetchImpl ?? ((input, init) => fetch(input, init));
  }

  /**
   * The headers of every request for path, the event stream's included: the
   * CSRF header, and the token when there is one, else the page value when
   * the session has one.
   */
  authHeaders(path: string): Record<string, string> {
    const h: Record<string, string> = { [CSRF_HEADER]: '1' };
    if (this.token) {
      h.Authorization = `Bearer ${this.token}`;
      return h;
    }
    const page = this.page?.valueFor(path);
    if (page) h[PAGE_HEADER] = page;
    return h;
  }

  /**
   * After err, the answer to a request for path with these headers: says
   * whether the request can be sent again, now with the page value that
   * another tab knows. meshi did nothing for a request without the right one.
   */
  async anotherPage(err: unknown, path: string, headers: Record<string, string>): Promise<boolean> {
    if (!(err instanceof ApiError) || err.code !== 'page_value_required' || !this.page) return false;
    return (await this.page.another(path, headers[PAGE_HEADER] ?? null)) !== null;
  }

  /**
   * After err, the answer to a request for want of a second factor with the
   * ticket sent: says whether the request can be sent again, with the ticket
   * that the person gave meanwhile. meshi did nothing for this one.
   */
  private async proved(err: unknown, method: string, path: string, sent: string | null): Promise<boolean> {
    if (!(err instanceof ApiError) || err.code !== 'second_factor_required' || !this.factor) return false;
    // A way of a later meshi that this page does not know: its message says it.
    if (err.reason !== 'code' && err.reason !== 'sign_in') return false;
    if (await this.factor.proveFor(method, path, err.reason, sent)) return true;
    throw new ApiError(err.status, err.code, err.reason === 'code' ? NO_CODE : NO_SIGN_IN, { reason: err.reason });
  }

  /**
   * Tells the client's callbacks about an error of a request made
   * without request(), such as the event stream's.
   */
  report(err: unknown): void {
    if (!(err instanceof ApiError)) return;
    if (endsSession(err)) this.onUnauthorized?.(err);
    else if (isAuthUnavailable(err)) this.onUnavailable?.(err);
  }

  async request<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
    return this.send(method, path, body, signal, { page: 1, factor: 2 });
  }

  /** again is how often the request may be sent anew, for the page value and for the ticket. */
  private async send<T>(method: string, path: string, body: unknown, signal: AbortSignal | undefined, again: { page: number; factor: number }): Promise<T> {
    const headers: Record<string, string> = { Accept: 'application/json', ...this.authHeaders(path) };
    const ticket = this.token || method === 'GET' ? null : (this.factor?.ticket() ?? null);
    if (ticket) headers[FACTOR_HEADER] = ticket;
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
    const page = res.headers.get(PAGE_HEADER);
    if (res.status === 204) {
      if (page) this.page?.keep(path, page, undefined);
      this.onAnswer?.();
      return undefined as T;
    }
    const text = await res.text();
    if (!res.ok) {
      const err = toApiError(res.status, res.statusText, text, res.headers);
      if (again.page && (await this.anotherPage(err, path, headers))) return this.send<T>(method, path, body, signal, { ...again, page: again.page - 1 });
      if (again.factor && (await this.proved(err, method, path, ticket))) return this.send<T>(method, path, body, signal, { ...again, factor: again.factor - 1 });
      this.report(err);
      throw err;
    }
    this.onAnswer?.();
    let answer: T;
    try {
      answer = (text ? JSON.parse(text) : undefined) as T;
    } catch {
      throw new ApiError(res.status, 'bad_response', `${method} ${path}: the answer is not JSON`);
    }
    if (page) this.page?.keep(path, page, answer);
    return answer;
  }

  /** request(), but a 404 (a server without the route) answers null. */
  private async optional<T>(path: string, signal?: AbortSignal): Promise<T | null> {
    try {
      return await this.request<T>('GET', path, undefined, signal);
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) return null;
      throw err;
    }
  }

  info(signal?: AbortSignal) {
    return this.request<Info>('GET', '/info', undefined, signal);
  }

  // Sign-in (docs/api.md, "Authentication"). These routes need no
  // principal; the steps after the password carry the step cookie.

  /** What the sign-in page offers; null from a server without sign-in sessions. */
  authMethods(signal?: AbortSignal) {
    return this.optional<AuthMethods>('/auth/methods', signal);
  }
  /** Exchanges a shared token for a session (sessions on); sets the session cookie. */
  loginToken(token: string) {
    return this.request<Session>('POST', '/auth/login/token', { token });
  }
  loginPassword(username: string, password: string) {
    return this.request<SignInStep>('POST', '/auth/login/password', { username, password });
  }
  loginMfa(answer: MfaAnswer) {
    return this.request<SignInStep>('POST', '/auth/login/mfa', answer);
  }
  /** Starts the TOTP enrolment of a sign-in that needs it. */
  startMfaEnrollment() {
    return this.request<TotpEnrollment>('POST', '/auth/login/mfa-enrollment');
  }
  confirmMfaEnrollment(code: string) {
    return this.request<EnrollmentConfirmed>('POST', '/auth/login/mfa-enrollment/confirm', { code });
  }
  /** Replaces a temporary or expired password during sign-in. */
  changeExpiredPassword(newPassword: string) {
    return this.request<SignInStep>('POST', '/auth/login/password-change', { newPassword });
  }
  logout() {
    return this.request<LogoutAnswer>('POST', '/auth/logout');
  }

  // The caller's own session.

  /** Who is signed in and what they may do; null from a server without the route. */
  session(signal?: AbortSignal) {
    return this.optional<Session>('/session', signal);
  }
  /** Counts as activity for the idle limit. */
  sessionActivity() {
    return this.request<void>('POST', '/session/activity');
  }
  changePassword(body: PasswordChange) {
    return this.request<void>('POST', '/session/password', body);
  }
  /** Starts (or replaces) the caller's TOTP; confirmTotp finishes it. */
  startTotp(password: string, code?: string) {
    return this.request<TotpEnrollment>('POST', '/session/mfa/totp', code ? { password, code } : { password });
  }
  /** startTotp right after a sign-in with a recovery code, with the ticket of that sign-in (newAppTicket). */
  startRecoveredTotp(ticket: string) {
    return this.request<TotpEnrollment>('POST', '/session/mfa/totp/recovered', { ticket });
  }
  async confirmTotp(code: string) {
    const answer = await this.request<RecoveryCodes>('POST', '/session/mfa/totp/confirm', { code });
    if (answer.factor) this.factor?.keep(answer.factor);
    return answer;
  }
  /** Proves the second factor again, and keeps the ticket that comes for it. */
  async proveFactor(proof: FactorProof) {
    const ticket = await this.factorTicket(proof);
    this.factor?.keep(ticket);
    return ticket;
  }
  /** Proves the second factor again; the ticket is the caller's to keep. */
  factorTicket(proof: FactorProof) {
    return this.request<FactorTicket>('POST', '/session/factor', proof);
  }
  newRecoveryCodes(password: string, code: string) {
    return this.request<RecoveryCodes>('POST', '/session/mfa/recovery-codes', { password, code });
  }
  /** The caller's own sessions; with user (access.read), that user's. */
  listSessions(user?: string, signal?: AbortSignal) {
    return this.request<SessionList>('GET', `/sessions${user ? `?user=${seg(user)}` : ''}`, undefined, signal);
  }
  endSession(name: string) {
    return this.request<void>('DELETE', `/sessions/${seg(name)}`);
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
  /** What meshi saw last on the server's disks. */
  getHostDisks(namespace: string, name: string, signal?: AbortSignal) {
    return this.request<HostDisks>('GET', `/hosts/${seg(namespace)}/${seg(name)}/disks`, undefined, signal);
  }

  /** What a wish would do to the disks; it stores nothing. */
  planDisks(namespace: string, name: string, wish: DiskPlanRequest, signal?: AbortSignal) {
    return this.request<DiskPlan>('POST', `/hosts/${seg(namespace)}/${seg(name)}/disks/plan`, wish, signal);
  }

  /** Saves the decision about the disks; it starts nothing. */
  saveDiskDecision(namespace: string, name: string, decision: DiskDecisionRequest) {
    return this.request<HostDisks>('PUT', `/hosts/${seg(namespace)}/${seg(name)}/disks/decision`, decision);
  }

  /** Takes the decision about the disks back, as it was read (resourceVersion). */
  removeDiskDecision(namespace: string, name: string, resourceVersion: string) {
    return this.request<HostDisks>('DELETE', `/hosts/${seg(namespace)}/${seg(name)}/disks/decision?resourceVersion=${seg(resourceVersion)}`);
  }
  /** Reads the host key the server shows on a port; it logs in to nothing and changes nothing. */
  readHostKey(namespace: string, name: string, port: number, signal?: AbortSignal) {
    return this.request<HostKeyAnswer>('POST', `/hosts/${seg(namespace)}/${seg(name)}/login/host-key`, { port }, signal);
  }
  /** Sets or replaces the host's own login. */
  setHostLogin(namespace: string, name: string, login: HostLoginInput) {
    return this.request<HostDetail>('PUT', `/hosts/${seg(namespace)}/${seg(name)}/login`, login);
  }
  /** Removes the host's own login, with its password or key. */
  removeHostLogin(namespace: string, name: string) {
    return this.request<HostDetail>('DELETE', `/hosts/${seg(namespace)}/${seg(name)}/login`);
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
  /**
   * Checks an install as the request would be, and starts nothing. It never carries
   * confirm: a meshi that does not know the check refuses it for want of that.
   */
  checkInstall(namespace: string, name: string, request: Omit<ActionRequest, 'confirm'>, signal?: AbortSignal) {
    return this.request<InstallCheck>('POST', `/hosts/${seg(namespace)}/${seg(name)}/actions?dryRun=true`, request, signal);
  }
  /** Cancels an operation: withdraws a waiting request, or stops one of several steps after its current step. */
  cancelOperation(namespace: string, name: string, id: string) {
    return this.request<OperationAnswer>('DELETE', `/hosts/${seg(namespace)}/${seg(name)}/actions/${seg(id)}`);
  }
  /** Withdraws a request that waits; an operation that has begun meanwhile goes on, and this is refused (409). */
  withdrawOperation(namespace: string, name: string, id: string) {
    return this.request<OperationAnswer>('DELETE', `/hosts/${seg(namespace)}/${seg(name)}/actions/${seg(id)}?waiting=true`);
  }
  /** Archives a host, with an optional reason. */
  archiveHost(namespace: string, name: string, reason: string) {
    return this.request<HostDetail>('POST', `/hosts/${seg(namespace)}/${seg(name)}/archive`, { reason });
  }
  /** Restores an archived host. */
  restoreHost(namespace: string, name: string) {
    return this.request<HostDetail>('DELETE', `/hosts/${seg(namespace)}/${seg(name)}/archive`);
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
  /**
   * Makes a new SSH key for the account in its Secret <name>-ssh. force does so
   * although servers wait in the rescue system, which go on letting the old one
   * in.
   */
  newSSHKey(namespace: string, name: string, force = false) {
    return this.request<Account>('POST', `/accounts/${seg(namespace)}/${seg(name)}/ssh-key`, force ? { force } : undefined);
  }

  /** The OS profiles of your own, of a namespace or of all. */
  listOSProfiles(namespace?: string, signal?: AbortSignal) {
    return this.request<OSProfileList>('GET', `/osprofiles${namespace ? `?namespace=${seg(namespace)}` : ''}`, undefined, signal);
  }
  createOSProfile(body: OSProfileCreate) {
    return this.request<OSProfile>('POST', '/osprofiles', body);
  }
  /** Replaces a profile's YAML. */
  patchOSProfile(namespace: string, name: string, yaml: string) {
    return this.request<OSProfile>('PATCH', `/osprofiles/${seg(namespace)}/${seg(name)}`, { yaml });
  }
  deleteOSProfile(namespace: string, name: string) {
    return this.request<void>('DELETE', `/osprofiles/${seg(namespace)}/${seg(name)}`);
  }
  /** What createOSProfile would leave, with ump's answer in valid; nothing is stored. */
  checkNewOSProfile(body: OSProfileCreate) {
    return this.request<OSProfile>('POST', '/osprofiles?dryRun=true', body);
  }
  /** What patchOSProfile would leave, with ump's answer in valid; nothing is stored. */
  checkOSProfile(namespace: string, name: string, yaml: string) {
    return this.request<OSProfile>('PATCH', `/osprofiles/${seg(namespace)}/${seg(name)}?dryRun=true`, { yaml });
  }
  /** The profiles ump's storage publishes; answers also when the storage cannot be read (error). */
  osProfileCatalogue(signal?: AbortSignal) {
    return this.request<OSProfileCatalogue>('GET', '/osprofile-catalogue', undefined, signal);
  }
  /** A published profile's file, its comments included. */
  publishedProfile(name: string, signal?: AbortSignal) {
    return this.request<PublishedProfileFile>('GET', `/osprofile-catalogue/${seg(name)}`, undefined, signal);
  }
}

/** What the dialog says that asked for the change, once the person declined the question. */
const NO_CODE = 'Nothing was changed: this needs a code from your authenticator app, and you gave none.';
const NO_SIGN_IN = 'Nothing was changed: this needs a new sign-in at your identity provider, and you made none.';

const str = (v: unknown) => (typeof v === 'string' ? v : undefined);

/** Reads an error answer: the API's error object, else the status. */
export function toApiError(status: number, statusText: string, text: string, headers?: Headers): ApiError {
  const retryAfter = parseRetryAfter(headers?.get('Retry-After') ?? null);
  try {
    const body = JSON.parse(text) as Partial<ErrorBody>;
    const e = body.error;
    if (e && typeof e.message === 'string') {
      const rules = Array.isArray(e.rules)
        ? e.rules.filter((r): r is PolicyViolation => typeof r?.rule === 'string' && typeof r.message === 'string')
        : [];
      return new ApiError(status, str(e.code) ?? 'error', e.message, {
        reason: str(e.reason),
        permission: str(e.permission),
        namespace: str(e.namespace),
        rules,
        retryAfter,
      });
    }
  } catch {
    // Not JSON: a proxy's page, say.
  }
  const fallback = text.trim() && text.length < 200 && !text.includes('<') ? text.trim() : statusText || 'request failed';
  return new ApiError(status, status === 401 ? 'unauthorized' : 'error', `HTTP ${status}: ${fallback}`, { retryAfter });
}
