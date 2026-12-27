// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The authentication part of the fake API (mockApi.ts): shared tokens,
// one browser's session cookie, local sign-in with its steps, the
// caller's session, and the permissions of the four roles. The cookie is
// state here: MSW in Node keeps no cookie jar.

import { http, HttpResponse } from 'msw';
import {
  ALL_NAMESPACES,
  PERMISSIONS,
  type AuthMethods,
  type FactorProof,
  type FactorTicket,
  type PeopleSetup,
  type Permission,
  type PermissionMap,
  type PrincipalInfo,
  type Role,
  type RoleGrant,
  type Session,
  type SessionInfo,
  type SignInMethod,
  type SignInNext,
} from '../api/types';

export const ADMIN_TOKEN = 'vitest-admin-token-for-the-mock-api-only';
export const VIEWER_TOKEN = 'vitest-viewer-token-for-the-mock-api-only';

/** The TOTP code the fake accepts, for every user and every enrolment. */
export const TOTP_CODE = '123456';
/** A code of the same app four minutes ago: only an enrolment says so. */
export const EARLIER_CODE = '246810';
/** What the API says to it. */
export const CLOCK_MESSAGE =
  'The code does not match now: it was right 4 minutes ago. If your app shows it at this moment, your phone and this server are about 4 minutes apart. The server has 14:02:10 UTC. Set the clock that is wrong, then type the code your app shows.';
/** How many codes meshi takes in one set-up of an app by somebody who is signed in. */
export const NEW_APP_CODES = 10;
/** The TOTP secret every enrolment shows. */
export const TOTP_SECRET = 'JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP';

export interface RecordedRequest {
  method: string;
  path: string;
  body: unknown;
}

export interface MockUser {
  name: string;
  displayName: string;
  method: SignInMethod;
  provider?: string;
  /** A local user's password; "" for provider users. */
  password: string;
  /** TOTP_CODE when the user has two-factor authentication, else "". */
  totp: string;
  /** Recovery codes not used yet. */
  recoveryCodes: string[];
  /** The password is temporary: sign-in asks for a new one. */
  mustChangePassword: boolean;
  disabled: boolean;
  roles: RoleGrant[];
}

/** A session the fake API knows. */
export interface MockSession {
  info: SessionInfo;
  principal: PrincipalInfo;
  roles: RoleGrant[];
  /** Set: every request with this session's cookie answers 401 session_ended with this reason. */
  ended: string | null;
  /** The page value of a local user's session, wanted with methods.pageValue. */
  page: string;
}

/** The step cookie of an unfinished local sign-in. */
export interface MockStep {
  user: string;
  next: SignInNext;
  /** The password was wrong: the code step fails whatever the code (with MFA required). */
  failed: boolean;
  /** A recovery code was used: done comes with a ticket for a new app. */
  recovered?: boolean;
  /** The page value of the step, wanted with methods.pageValue. */
  page?: string;
  /** The codes a signed-in user has sent in this set-up of an app: meshi takes NEW_APP_CODES. */
  codes?: number;
}

export interface MockAuth {
  /** GET /api/v1/auth/methods; null answers 404 (a server without sign-in sessions). */
  methods: AuthMethods | null;
  /** What GET /api/v1/info says to the admin token of how people get accounts; null for nothing. */
  people: PeopleSetup | null;
  /** With local users: whether every user needs TOTP. */
  mfaRequired: boolean;
  users: MockUser[];
  /** The browser's session cookie: the session it names, or null. */
  cookie: MockSession | null;
  /** Other sessions of the users (for GET /api/v1/sessions). */
  sessions: MockSession[];
  step: MockStep | null;
  /** While true, requests with the cookie and sign-ins answer 503 auth_unavailable. */
  unavailable: boolean;
  /** Retry-After of the 503s, in seconds. */
  retryAfter: number;
  /** What POST /api/v1/auth/logout answers as providerLogoutURL. */
  providerLogoutURL: string | null;
  /** POST /api/v1/session/activity calls. */
  activity: number;
  /** Requests that came without X-Meshi-CSRF: 1 (the UI sends it on every request). */
  withoutCsrf: RecordedRequest[];
  /** The newAppTicket of the last sign-in with a recovery code; null once it is over. */
  newAppTicket: string | null;
  /** Requests refused for the page value: the path, and the value sent ("" for none). */
  pageRefused: { path: string; value: string }[];
  /**
   * What lets somebody in or gives a right needs the ticket of a second factor
   * (X-Meshi-Factor) of those who can prove one. Off in the tests that are about
   * something else: as an older meshi.
   */
  asksAgain: boolean;
  /** The tickets that hold, and the session each is of. */
  tickets: Map<string, string>;
  /** The codes and purposes POST /api/v1/session/factor was asked with. */
  proofs: FactorProof[];
}

const grant = (role: Role, ...namespaces: string[]): RoleGrant => ({ role, namespaces, bindings: [`${role}-binding`] });

/**
 * Users of the fake: alice (user-admin and admin), bob (viewer), otto
 * (operator in lab, viewer in default), nina (a temporary password, no
 * TOTP yet), and carol, a provider user without a role.
 */
export function mockUsers(): MockUser[] {
  const local = { method: 'local' as const, recoveryCodes: [], mustChangePassword: false, disabled: false };
  return [
    {
      ...local,
      name: 'alice',
      displayName: 'Alice Example',
      password: 'alice-password-1',
      totp: TOTP_CODE,
      recoveryCodes: ['rc-alice-1', 'rc-alice-2'],
      roles: [grant('user-admin', ALL_NAMESPACES), grant('admin', ALL_NAMESPACES)],
    },
    { ...local, name: 'bob', displayName: 'Bob Example', password: 'bob-password-1', totp: TOTP_CODE, roles: [grant('viewer', ALL_NAMESPACES)] },
    {
      ...local,
      name: 'otto',
      displayName: 'Otto Example',
      password: 'otto-password-1',
      totp: TOTP_CODE,
      roles: [grant('operator', 'lab'), grant('viewer', 'default')],
    },
    {
      ...local,
      name: 'nina',
      displayName: 'Nina Example',
      password: 'temporary-1',
      totp: '',
      mustChangePassword: true,
      roles: [grant('viewer', ALL_NAMESPACES)],
    },
    { ...local, name: 'carol', displayName: 'Carol Example', password: '', totp: '', method: 'oidc', provider: 'google', roles: [] },
  ];
}

/** Without sign-in sessions: tokens only, as an installation without publicURL. */
export const TOKEN_METHODS: AuthMethods = { sessions: false, tokens: true, identityProviders: [] };

/** With sign-in sessions: tokens, local users and two providers. */
export function sessionMethods(): AuthMethods {
  return {
    sessions: true,
    publicURL: 'http://localhost:3000',
    tokens: true,
    local: { minLength: 15, maxLength: 128, composition: 'letters-and-digits' },
    identityProviders: [
      { id: 'google', displayName: 'Google', icon: 'google', available: true, loginURL: '/auth/login/google' },
      { id: 'corp', displayName: 'Example Corp', icon: 'microsoft', available: false, loginURL: '/auth/login/corp' },
    ],
  };
}

export function createMockAuth(): MockAuth {
  return {
    methods: TOKEN_METHODS,
    people: null,
    mfaRequired: true,
    users: mockUsers(),
    cookie: null,
    sessions: [],
    step: null,
    unavailable: false,
    retryAfter: 30,
    providerLogoutURL: null,
    activity: 0,
    withoutCsrf: [],
    newAppTicket: null,
    pageRefused: [],
    asksAgain: false,
    tickets: new Map(),
    proofs: [],
  };
}

const ROLE_PERMISSIONS: Record<Role, Permission[]> = {
  viewer: ['inventory.read'],
  operator: ['inventory.read', 'hosts.operate', 'hosts.update', 'accounts.sync', 'hosts.install'],
  admin: ['inventory.read', 'hosts.operate', 'hosts.update', 'accounts.sync', 'hosts.install', 'hosts.force', 'hosts.shell', 'hosts.delete', 'accounts.write'],
  'user-admin': ['access.read', 'access.manage'],
};

/** What roles hold per namespace, as the API's Grants.Permissions. */
export function permissionsOf(roles: RoleGrant[]): PermissionMap {
  const out: Record<string, Permission[]> = {};
  for (const perm of PERMISSIONS) {
    const holding = roles.filter((g) => ROLE_PERMISSIONS[g.role].includes(perm));
    if (holding.some((g) => g.namespaces.includes(ALL_NAMESPACES))) {
      (out[ALL_NAMESPACES] ??= []).push(perm);
      continue;
    }
    for (const g of holding) {
      if (g.role === 'user-admin') continue;
      for (const ns of g.namespaces) {
        const list = (out[ns] ??= []);
        if (!list.includes(perm)) list.push(perm);
      }
    }
  }
  return out;
}

/** Who sent a request, and what they hold. */
export interface Caller {
  principal: PrincipalInfo;
  roles: RoleGrant[];
  /** The cookie's session; null for bearer tokens. */
  session: MockSession | null;
}

export function callerCan(c: Caller, perm: Permission, namespace: string): boolean {
  const perms = permissionsOf(c.roles);
  if (perms[ALL_NAMESPACES]?.includes(perm)) return true;
  return namespace !== '' && (perms[namespace]?.includes(perm) ?? false);
}

/** The namespaces where c may read; null for all. */
export function readableNamespaces(c: Caller): string[] | null {
  const perms = permissionsOf(c.roles);
  if (perms[ALL_NAMESPACES]?.includes('inventory.read')) return null;
  return Object.keys(perms).filter((ns) => perms[ns]?.includes('inventory.read'));
}

/** As the API's Info.role: the highest of admin, operator, viewer and user-admin held anywhere; "" for none. */
export function highestRole(c: Caller): Role | '' {
  for (const role of ['admin', 'operator', 'viewer', 'user-admin'] as const) {
    if (c.roles.some((g) => g.role === role && g.namespaces.length > 0)) return role;
  }
  return '';
}

function tokenCaller(role: 'admin' | 'viewer'): Caller {
  return {
    principal: { name: `token:${role}`, kind: 'Token', method: 'token', mfa: false, authTime: null },
    roles: [{ role, namespaces: [ALL_NAMESPACES] }],
    session: null,
  };
}

export function apiError(status: number, code: string, message: string, extra: Record<string, unknown> = {}, headers?: HeadersInit) {
  return HttpResponse.json({ error: { code, message, ...extra } }, { status, headers });
}

const UNSAFE = new Set(['POST', 'PUT', 'PATCH', 'DELETE']);

let sessionCounter = 0;
let pageCounter = 0;
const newPage = () => `page-value-${++pageCounter}`;

/**
 * The 401 of a cookie without the page value it needs (wanted), or null.
 * Only local users' sessions and sign-in steps have one, on an http address.
 */
function pageProblem(auth: MockAuth, request: Request, wanted: string): Response | null {
  const value = request.headers.get('X-Meshi-Page') ?? '';
  if (!auth.methods?.pageValue || value === wanted) return null;
  auth.pageRefused.push({ path: new URL(request.url).pathname, value });
  return apiError(401, 'page_value_required', 'On an http address meshi answers only the page on which you signed in.');
}

function newSession(principal: PrincipalInfo, roles: RoleGrant[]): MockSession {
  sessionCounter++;
  const now = Date.now();
  const iso = (ms: number) => new Date(ms).toISOString();
  return {
    principal,
    roles,
    ended: null,
    page: newPage(),
    info: {
      name: `s-01jtest${String(sessionCounter).padStart(18, '0')}`,
      user: principal.user,
      method: principal.method,
      provider: principal.provider,
      createdAt: iso(now),
      lastActivityAt: iso(now),
      idleExpiresAt: iso(now + 15 * 60_000),
      expiresAt: iso(now + 8 * 3600_000),
      address: '192.0.2.10',
      current: true,
    },
  };
}

/** Signs the browser in as a user of auth.users: the session cookie the API would set. */
export function signInAs(auth: MockAuth, name: string): MockSession {
  const u = auth.users.find((x) => x.name === name);
  if (!u) throw new Error(`no mock user ${name}`);
  const s = newSession(
    {
      name: `user:${u.name}`,
      kind: 'User',
      user: u.name,
      displayName: u.displayName,
      method: u.method,
      provider: u.provider,
      groups: [],
      mfa: u.totp !== '',
      authTime: new Date().toISOString(),
    },
    u.roles,
  );
  auth.cookie = s;
  return s;
}

/** Signs the browser in with a shared token exchanged for a session. */
function signInWithToken(auth: MockAuth, role: 'admin' | 'viewer'): MockSession {
  const c = tokenCaller(role);
  const s = newSession({ ...c.principal, authTime: new Date().toISOString() }, c.roles);
  auth.cookie = s;
  return s;
}

function sessionAnswer(c: Caller): Session {
  return {
    principal: c.principal,
    session: c.session ? c.session.info : null,
    permissions: permissionsOf(c.roles),
    roles: c.roles,
  };
}

const unavailable = (auth: MockAuth) =>
  apiError(503, 'auth_unavailable', 'meshi cannot check sign-ins right now', {}, { 'Retry-After': String(auth.retryAfter) });

/**
 * Checks the X-Meshi-CSRF header as the API does: an unsafe request
 * without it is refused unless it carries a bearer token. Records every
 * request without it.
 */
export function csrfGuard(auth: MockAuth, request: Request, recorded: RecordedRequest): Response | null {
  if (request.headers.get('X-Meshi-CSRF') === '1') return null;
  auth.withoutCsrf.push(recorded);
  if (!UNSAFE.has(request.method) || request.headers.get('Authorization') !== null) return null;
  return apiError(403, 'csrf_header_missing', 'unsafe requests need the header X-Meshi-CSRF: 1');
}

/** Finds who sent a request: an error answer, or the caller. */
export function authenticate(auth: MockAuth, request: Request): Response | Caller {
  const header = request.headers.get('Authorization');
  if (header !== null) {
    if (header === `Bearer ${ADMIN_TOKEN}`) return tokenCaller('admin');
    if (header === `Bearer ${VIEWER_TOKEN}`) return tokenCaller('viewer');
  } else if (auth.cookie && auth.methods?.sessions) {
    const s = auth.cookie;
    if (auth.unavailable) return unavailable(auth);
    if (s.ended) {
      return apiError(401, 'session_ended', `You were signed out (${s.ended}).`, { reason: s.ended });
    }
    const refused = s.principal.method === 'local' ? pageProblem(auth, request, s.page) : null;
    if (refused) return refused;
    return { principal: s.principal, roles: s.roles, session: s };
  }
  return HttpResponse.json(
    { error: { code: 'unauthorized', message: 'missing or unknown bearer token' } },
    { status: 401, headers: { 'WWW-Authenticate': 'Bearer' } },
  );
}

let ticketCounter = 0;

/** A ticket for a session, as the API gives one for a code or a sign-in. */
export function newTicket(auth: MockAuth, s: MockSession): FactorTicket {
  const ticket = `factor-ticket-${++ticketCounter}`;
  auth.tickets.set(ticket, s.info.name);
  return { ticket, validUntil: new Date(Date.now() + 15 * 60_000).toISOString() };
}

/** How the caller proves their second factor again; null for who cannot. */
function factorWay(auth: MockAuth, c: Caller): 'code' | 'sign_in' | null {
  if (c.principal.kind !== 'User') return null;
  if (c.principal.method === 'local') return auth.users.find((u) => u.name === c.principal.user)?.totp ? 'code' : null;
  return c.principal.method === 'oidc' && c.principal.mfa ? 'sign_in' : null;
}

/** The 403 of a change of access without the ticket it needs, or null. Whoever cannot get one goes on without. */
export function factorProblem(auth: MockAuth, request: Request, c: Caller): Response | null {
  const way = auth.asksAgain ? factorWay(auth, c) : null;
  if (!way || auth.tickets.get(request.headers.get('X-Meshi-Factor') ?? '') === c.session?.info.name) return null;
  const needs = way === 'code' ? 'a code from your authenticator app' : 'a sign-in with Google';
  const message = `Nothing was changed. This needs ${needs} from the last 15 minutes. If the page does not ask for it, reload the page and try again.`;
  return apiError(403, 'second_factor_required', message, { reason: way });
}

/** A 403 for a permission the caller lacks in namespace. */
export function forbidden(c: Caller, perm: Permission, namespace: string) {
  return apiError(403, 'forbidden', `${c.principal.name} may not ${perm} in namespace ${namespace}`, {
    permission: perm,
    namespace,
  });
}

const API = '*/api/v1';

type Recorder = (request: Request) => Promise<{ body: unknown; recorded: RecordedRequest }>;

/** The handlers of the sign-in routes and of the caller's session. */
export function authHandlers(auth: MockAuth, record: Recorder) {
  // The page value comes with every answer that sets a cookie of a local user.
  const withPage = (page: string) => ({ headers: auth.methods?.pageValue ? { 'X-Meshi-Page': page } : undefined });
  const nextStep = (step: MockStep, extra: Record<string, unknown> = {}) => {
    auth.step = { ...step, page: newPage() };
    return HttpResponse.json({ next: step.next, ...extra }, withPage(auth.step.page!));
  };
  const finish = (user: MockUser, recovered: boolean, extra: Record<string, unknown> = {}) => {
    auth.step = null;
    const s = signInAs(auth, user.name);
    if (user.totp && !recovered) extra = { ...extra, factor: newTicket(auth, s) };
    auth.newAppTicket = recovered ? `new-app-ticket-${s.info.name}` : null;
    return HttpResponse.json({ next: 'done', ...extra, ...(recovered ? { newAppTicket: auth.newAppTicket } : {}) }, withPage(s.page));
  };
  const afterSecondFactor = (user: MockUser, recovered = false, extra: Record<string, unknown> = {}) =>
    user.mustChangePassword
      ? nextStep({ user: user.name, next: 'password-change', failed: false, recovered }, extra)
      : finish(user, recovered, extra);
  const invalid = () => {
    auth.step = null;
    return apiError(
      401,
      'invalid_credentials',
      `Sign-in failed. Check your user name, password${auth.mfaRequired ? ' and code' : ''}. After 10 failed attempts an account is locked for 30 minutes.`,
    );
  };
  // A sign-in route: CSRF, sessions on, the store answering.
  const signInRoute = async (request: Request) => {
    const { body, recorded } = await record(request);
    const refused = csrfGuard(auth, request, recorded);
    if (refused) return { refused, body };
    if (!auth.methods?.sessions) return { refused: apiError(404, 'not_found', 'sign-in sessions are off'), body };
    if (auth.unavailable) return { refused: unavailable(auth), body };
    return { refused: null, body };
  };
  const stepUser = (want: SignInNext, request: Request) => {
    const step = auth.step;
    if (!step || step.next !== want) return null;
    if (step.page !== undefined && pageProblem(auth, request, step.page)) return null;
    return { step, user: auth.users.find((u) => u.name === step.user) ?? null };
  };
  // A route of the caller's own session.
  const selfRoute = async (request: Request) => {
    const { body, recorded } = await record(request);
    const refused = csrfGuard(auth, request, recorded);
    if (refused) return { refused, body, caller: null };
    const c = authenticate(auth, request);
    if (c instanceof Response) return { refused: c, body, caller: null };
    return { refused: null, body, caller: c };
  };
  const localUserOf = (c: Caller) => (c.principal.kind === 'User' ? auth.users.find((u) => u.name === c.principal.user) : undefined);
  const newCodes = (user: MockUser, prefix: string) => {
    user.recoveryCodes = Array.from({ length: 10 }, (_, i) => `${prefix}-${user.name}-${i + 1}`);
    return [...user.recoveryCodes];
  };
  /** The password and, with TOTP, its code or a recovery code, which is used up. */
  const ownFactors = (user: MockUser, password: string | undefined, code: string | undefined) => {
    if (password !== user.password) return false;
    if (user.totp === '' || code === user.totp) return true;
    const i = user.recoveryCodes.indexOf(code ?? '');
    if (i < 0) return false;
    user.recoveryCodes.splice(i, 1);
    return true;
  };
  /** The 401 of a code that does not confirm a new app. */
  const wrongNewCode = (body: unknown) =>
    (body as { code?: string } | undefined)?.code === EARLIER_CODE
      ? apiError(401, 'invalid_credentials', CLOCK_MESSAGE, { reason: 'clock' })
      : apiError(401, 'invalid_credentials', 'The code is not right.');
  const enrollment = (user: MockUser) => ({
    secret: TOTP_SECRET,
    otpauthURI: `otpauth://totp/meshi:${user.name}?secret=${TOTP_SECRET}&issuer=meshi`,
  });

  return [
    http.get(`${API}/auth/methods`, async ({ request }) => {
      const { recorded } = await record(request);
      csrfGuard(auth, request, recorded);
      if (!auth.methods) return apiError(404, 'not_found', 'no route');
      return HttpResponse.json(auth.methods);
    }),

    http.post(`${API}/auth/login/token`, async ({ request }) => {
      const { refused, body } = await signInRoute(request);
      if (refused) return refused;
      const t = (body as { token?: string } | undefined)?.token;
      if (t !== ADMIN_TOKEN && t !== VIEWER_TOKEN) return apiError(401, 'invalid_token', 'the token is not one of meshi');
      const s = signInWithToken(auth, t === ADMIN_TOKEN ? 'admin' : 'viewer');
      return HttpResponse.json(sessionAnswer({ principal: s.principal, roles: s.roles, session: s }));
    }),

    http.post(`${API}/auth/login/password`, async ({ request }) => {
      const { refused, body } = await signInRoute(request);
      if (refused) return refused;
      if (!auth.methods?.local) return apiError(404, 'not_found', 'local users are off');
      const { username, password } = (body ?? {}) as { username?: string; password?: string };
      const user = auth.users.find((u) => u.name === username && u.method === 'local');
      const ok = !!user && !user.disabled && user.password !== '' && user.password === password;
      if (auth.mfaRequired) {
        if (ok && user.totp === '') {
          return nextStep({ user: user.name, next: 'mfa-enrollment', failed: false });
        }
        // A wrong password still leads to the code step.
        return nextStep({ user: username ?? '', next: 'mfa', failed: !ok });
      }
      if (!ok) return invalid();
      if (user.totp !== '') return nextStep({ user: user.name, next: 'mfa', failed: false });
      return afterSecondFactor(user);
    }),

    http.post(`${API}/auth/login/mfa`, async ({ request }) => {
      const { refused, body } = await signInRoute(request);
      if (refused) return refused;
      const at = stepUser('mfa', request);
      if (!at) return apiError(401, 'invalid_session', 'no sign-in under way');
      const { code, recoveryCode } = (body ?? {}) as { code?: string; recoveryCode?: string };
      const user = at.user;
      if (at.step.failed || !user || user.totp === '') return invalid();
      if (recoveryCode !== undefined) {
        const i = user.recoveryCodes.indexOf(recoveryCode);
        if (i < 0) return invalid();
        user.recoveryCodes.splice(i, 1);
        return afterSecondFactor(user, true, { recoveryCodesLeft: user.recoveryCodes.length });
      } else if (code !== user.totp) {
        return invalid();
      }
      return afterSecondFactor(user);
    }),

    http.post(`${API}/auth/login/mfa-enrollment`, async ({ request }) => {
      const { refused } = await signInRoute(request);
      if (refused) return refused;
      const at = stepUser('mfa-enrollment', request);
      if (!at?.user) return apiError(401, 'invalid_session', 'no sign-in under way');
      at.step.page = newPage();
      return HttpResponse.json(enrollment(at.user), withPage(at.step.page));
    }),

    http.post(`${API}/auth/login/mfa-enrollment/confirm`, async ({ request }) => {
      const { refused, body } = await signInRoute(request);
      if (refused) return refused;
      const at = stepUser('mfa-enrollment', request);
      if (!at?.user) return apiError(401, 'invalid_session', 'no sign-in under way');
      if ((body as { code?: string } | undefined)?.code !== TOTP_CODE) return wrongNewCode(body);
      const user = at.user;
      user.totp = TOTP_CODE;
      return afterSecondFactor(user, false, { recoveryCodes: newCodes(user, 'rc') });
    }),

    http.post(`${API}/auth/login/password-change`, async ({ request }) => {
      const { refused, body } = await signInRoute(request);
      if (refused) return refused;
      const at = stepUser('password-change', request);
      if (!at?.user) return apiError(401, 'invalid_session', 'no sign-in under way');
      const pw = (body as { newPassword?: string } | undefined)?.newPassword ?? '';
      const min = auth.methods?.local?.minLength ?? 15;
      const rules = [];
      if (pw.length < min) rules.push({ rule: 'too_short', message: `shorter than ${min} characters` });
      if (!/\p{L}/u.test(pw) || !/\p{Nd}/u.test(pw)) rules.push({ rule: 'letters_and_digits', message: 'needs a letter and a digit' });
      if (pw === at.user.password) rules.push({ rule: 'reused', message: 'one of your last passwords' });
      if (rules.length) return apiError(422, 'password_policy', 'The new password breaks the password rules.', { rules });
      at.user.password = pw;
      at.user.mustChangePassword = false;
      return finish(at.user, at.step.recovered === true);
    }),

    http.post(`${API}/auth/logout`, async ({ request }) => {
      const { recorded } = await record(request);
      const refused = csrfGuard(auth, request, recorded);
      if (refused) return refused;
      auth.cookie = null;
      return HttpResponse.json(auth.providerLogoutURL ? { providerLogoutURL: auth.providerLogoutURL } : {});
    }),

    http.get(`${API}/session`, async ({ request }) => {
      const { refused, caller } = await selfRoute(request);
      if (!caller) return refused;
      return HttpResponse.json(sessionAnswer(caller));
    }),

    // Activity is a keep-alive the UI sends on its own while the person
    // works: counted in auth.activity, not recorded among the requests,
    // so that tests of the pages see only what the person did.
    http.post(`${API}/session/activity`, ({ request }) => {
      const refused = csrfGuard(auth, request, { method: 'POST', path: '/api/v1/session/activity', body: undefined });
      if (refused) return refused;
      const caller = authenticate(auth, request);
      if (caller instanceof Response) return caller;
      if (!caller.session) return apiError(404, 'not_found', 'a bearer token has no session');
      auth.activity++;
      const s = caller.session.info;
      const now = Date.now();
      s.lastActivityAt = new Date(now).toISOString();
      s.idleExpiresAt = new Date(now + 15 * 60_000).toISOString();
      return new HttpResponse(null, { status: 204 });
    }),

    http.post(`${API}/session/password`, async ({ request }) => {
      const { refused, body, caller } = await selfRoute(request);
      if (!caller) return refused;
      const user = localUserOf(caller);
      if (!user || user.method !== 'local') return apiError(403, 'forbidden', 'only local users have a password');
      const b = (body ?? {}) as { currentPassword?: string; newPassword?: string; code?: string };
      if (b.currentPassword !== user.password || (user.totp !== '' && b.code !== user.totp)) {
        return apiError(401, 'invalid_credentials', 'The password or code is not right.');
      }
      const min = auth.methods?.local?.minLength ?? 15;
      if ((b.newPassword ?? '').length < min) {
        return apiError(422, 'password_policy', 'The new password breaks the password rules.', {
          rules: [{ rule: 'too_short', message: `shorter than ${min} characters` }],
        });
      }
      user.password = b.newPassword ?? '';
      return new HttpResponse(null, { status: 204 });
    }),

    http.post(`${API}/session/mfa/totp`, async ({ request }) => {
      const { refused, body, caller } = await selfRoute(request);
      if (!caller) return refused;
      const user = localUserOf(caller);
      if (!user || user.method !== 'local') return apiError(403, 'forbidden', 'only local users have two-factor authentication');
      const b = (body ?? {}) as { password?: string; code?: string };
      if (!ownFactors(user, b.password, b.code)) return apiError(401, 'invalid_credentials', 'The password or code is not right.');
      auth.step = { user: user.name, next: 'mfa-enrollment', failed: false };
      return HttpResponse.json(enrollment(user));
    }),

    http.post(`${API}/session/mfa/totp/recovered`, async ({ request }) => {
      const { refused, body, caller } = await selfRoute(request);
      if (!caller) return refused;
      const user = localUserOf(caller);
      const ticket = (body as { ticket?: string } | undefined)?.ticket;
      if (!user || auth.newAppTicket === null || ticket !== auth.newAppTicket) {
        return apiError(409, 'conflict', 'The time to set up a new app without a code is over.');
      }
      auth.step = { user: user.name, next: 'mfa-enrollment', failed: false };
      return HttpResponse.json(enrollment(user));
    }),

    http.post(`${API}/session/mfa/totp/confirm`, async ({ request }) => {
      const { refused, body, caller } = await selfRoute(request);
      if (!caller) return refused;
      const user = localUserOf(caller);
      if (!user || auth.step?.user !== user.name) return apiError(409, 'conflict', 'no enrolment under way');
      auth.step.codes = (auth.step.codes ?? 0) + 1;
      if (auth.step.codes > NEW_APP_CODES) {
        return apiError(409, 'conflict', 'meshi takes no more than 10 codes in one set-up of an app.', { reason: 'too_many_codes' });
      }
      if ((body as { code?: string } | undefined)?.code !== TOTP_CODE) return wrongNewCode(body);
      auth.step = null;
      auth.newAppTicket = null;
      user.totp = TOTP_CODE;
      const s = signInAs(auth, user.name);
      return HttpResponse.json({ recoveryCodes: newCodes(user, 'rc'), factor: newTicket(auth, s) }, withPage(s.page));
    }),

    http.post(`${API}/session/factor`, async ({ request }) => {
      const { refused, body, caller } = await selfRoute(request);
      if (!caller) return refused;
      if (!auth.asksAgain) return apiError(404, 'not_found', 'no route');
      const proof = (body ?? {}) as FactorProof;
      auth.proofs.push(proof);
      const way = factorWay(auth, caller);
      if (!way && caller.principal.method === 'oidc') {
        return apiError(403, 'second_factor_unavailable', 'Google did not tell meshi of a second factor at your sign-in.', { reason: 'not_shown' });
      }
      if (!way || !caller.session) return apiError(403, 'second_factor_unavailable', 'You have no authenticator app in meshi.', { reason: 'no_app' });
      if (way === 'code' && proof.code === undefined) return apiError(422, 'validation', 'code: enter the code that your authenticator app shows now');
      if (way === 'code' && proof.code !== TOTP_CODE) {
        return apiError(
          401,
          'invalid_credentials',
          'The code was not accepted. Type the one that your app shows now. After 10 failed attempts an account is locked for 30 minutes, and no code is accepted meanwhile.',
        );
      }
      if (way === 'sign_in' && Date.now() - Date.parse(caller.session.info.createdAt) > 60_000) {
        return apiError(403, 'second_factor_unavailable', 'Your sign-in is more than a minute ago. Sign in again with Google.', { reason: 'sign_in' });
      }
      return HttpResponse.json(newTicket(auth, caller.session));
    }),

    http.post(`${API}/session/mfa/recovery-codes`, async ({ request }) => {
      const { refused, body, caller } = await selfRoute(request);
      if (!caller) return refused;
      const user = localUserOf(caller);
      if (!user || user.totp === '') return apiError(403, 'forbidden', 'only local users with two-factor authentication');
      const b = (body ?? {}) as { password?: string; code?: string };
      if (!ownFactors(user, b.password, b.code)) return apiError(401, 'invalid_credentials', 'The password or code is not right.');
      return HttpResponse.json({ recoveryCodes: newCodes(user, 'rc2') });
    }),

    http.get(`${API}/sessions`, async ({ request }) => {
      const { refused, caller } = await selfRoute(request);
      if (!caller) return refused;
      if (!caller.session) return HttpResponse.json({ items: [] });
      // A token session sees only itself; a user, all of theirs.
      const others =
        caller.principal.kind === 'User'
          ? auth.sessions.filter((s) => s !== caller.session && s.principal.user === caller.principal.user)
          : [];
      return HttpResponse.json({
        items: [{ ...caller.session.info, current: true }, ...others.map((s) => ({ ...s.info, current: false }))],
      });
    }),

    http.delete(`${API}/sessions/:name`, async ({ request, params }) => {
      const { refused, caller } = await selfRoute(request);
      if (!caller) return refused;
      const name = String(params.name);
      if (caller.session?.info.name === name) {
        auth.cookie = null;
        return new HttpResponse(null, { status: 204 });
      }
      const i = auth.sessions.findIndex((s) => s.info.name === name && s.principal.user === caller.principal.user);
      if (i < 0) return apiError(404, 'not_found', `no session ${name}`);
      auth.sessions.splice(i, 1);
      return new HttpResponse(null, { status: 204 });
    }),
  ];
}
