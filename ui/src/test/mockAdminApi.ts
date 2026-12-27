// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The administration part of the fake API: users, role bindings, every
// user's sessions, identity providers with a test sign-in result, and the
// roles. It answers as design section 4.4 says the API does: access.read
// to read, access.manage to change, and the refusals escalation,
// self_grant, last_user_admin and conflict (configuration bindings), each
// with its reason. It shares the sign-in state (callers, the session
// cookie, other sessions) with mockAuth.ts; give its handlers as
// overrides of renderApp, or use renderAdmin.

import { http, HttpResponse, type HttpHandler } from 'msw';
import type {
  ProviderStatus,
  ProviderTestResult,
  RoleBinding,
  RoleBindingCreate,
  RoleBindingUpdate,
  RoleDefinition,
  SignInSettings,
  Subject,
  User,
  UserCreate,
  UserPatch,
} from '../api/admin';
import { ALL_NAMESPACES, ROLES, type BelowFloor, type Permission, type Role, type RoleGrant } from '../api/types';
import { info as baseInfo } from './fixtures';
import { createMockState, type MockState } from './mockApi';
import {
  apiError,
  authenticate,
  callerCan,
  csrfGuard,
  factorProblem,
  highestRole,
  permissionsOf,
  type Caller,
  type MockSession,
  type MockUser,
  type RecordedRequest,
} from './mockAuth';
import { renderApp, type RenderAppOptions } from './render';

/** The temporary password every creation and reset of the fake answers. */
export const TEMPORARY_PASSWORD = 'Tmp-4f7k-Q9zr-2mXc-8Lwp';

export interface MockAdmin {
  /** Users as the API lists them; their roles are computed from the bindings. */
  users: User[];
  /** MeshiRoleBindings and the bindings of auth.yaml (source configuration). */
  bindings: RoleBinding[];
  providers: ProviderStatus[];
  /** What stands against a stolen password or session, for each way to sign in. */
  signIn: SignInSettings;
  /** The caller is the only person who can manage access. */
  onlyManager: boolean;
  /** The caller's test sign-in results, by provider ID. */
  tests: Record<string, ProviderTestResult>;
}

const DAY = 24 * 3600_000;
const iso = (offsetMs: number) => new Date(Date.now() + offsetMs).toISOString();
/** The day of an offset from now in UTC, as the API writes it: 2027-06-30. */
const day = (offsetMs: number) => iso(offsetMs).slice(0, 10);

const local = (name: string, displayName: string, extra: Partial<User> = {}): User => ({
  name,
  type: 'Local',
  displayName,
  email: `${name}@example.com`,
  state: 'Active',
  provider: '',
  username: '',
  disabled: false,
  mfa: true,
  recoveryCodesLeft: 10,
  lastSignIn: iso(-2 * 3600_000),
  lockedUntil: null,
  passwordMustChange: false,
  roles: [],
  createdBy: 'user:alice',
  resourceVersion: '1',
  ...extra,
});

const binding = (name: string, role: Role, namespaces: string[], subjects: Subject[], extra: Partial<RoleBinding> = {}): RoleBinding => ({
  name,
  role,
  description: '',
  source: 'api',
  namespaces,
  subjects,
  expiresAt: null,
  expired: false,
  warnings: [],
  resourceVersion: '1',
  ...extra,
});

/** The subject of carol at google: a provider user. */
export const CAROL_SUBJECT = '109876543210987654321';

/**
 * Users: alice (user-admin and admin), bob (viewer), otto (operator in
 * lab, viewer in default), nina (a temporary password), uma (user-admin
 * only: she cannot give inventory roles), lena (locked), max (inactive),
 * dora (disabled) and carol, who signs in with Google. Bindings for each,
 * a configuration binding, one of kubectl that expires, an expired one,
 * and one that names a user who does not exist.
 */
export function createMockAdmin(): MockAdmin {
  return {
    users: [
      local('alice', 'Alice Example', { recoveryCodesLeft: 9, createdBy: '' }),
      local('bob', 'Bob Example'),
      local('otto', 'Otto Example'),
      local('nina', 'Nina Example', { state: 'PendingPasswordChange', mfa: false, recoveryCodesLeft: 0, passwordMustChange: true, lastSignIn: null }),
      local('uma', 'Uma Example'),
      local('lena', 'Lena Example', { state: 'Locked', lockedUntil: iso(20 * 60_000) }),
      local('max', 'Max Example', { state: 'Inactive', lastSignIn: iso(-120 * DAY) }),
      local('dora', 'Dora Example', { state: 'Disabled', disabled: true }),
      {
        ...local('google-carol', 'Carol Example'),
        type: 'External',
        email: '',
        provider: 'google',
        username: 'carol@example.com',
        subject: CAROL_SUBJECT,
        mfa: false,
        recoveryCodesLeft: 0,
        createdBy: '',
      },
    ],
    bindings: [
      binding('platform-admins', 'user-admin', [ALL_NAMESPACES], [{ kind: 'Group', provider: 'corp', name: 'platform-admins' }], {
        source: 'configuration',
        description: 'The first administrators.',
      }),
      binding('alice-admin', 'admin', [ALL_NAMESPACES], [{ kind: 'User', name: 'alice' }]),
      binding('access-admins', 'user-admin', [ALL_NAMESPACES], [
        { kind: 'User', name: 'alice' },
        { kind: 'User', name: 'uma' },
      ]),
      binding('viewers', 'viewer', [ALL_NAMESPACES], [
        { kind: 'User', name: 'bob' },
        { kind: 'User', name: 'nina' },
        { kind: 'User', name: 'max' },
      ]),
      binding('lab-operators', 'operator', ['lab'], [{ kind: 'User', name: 'otto' }], {
        source: 'kubernetes',
        description: 'Team lab runs its own hosts.',
        expiresAt: iso(60 * DAY),
      }),
      binding('default-viewers', 'viewer', ['default'], [
        { kind: 'User', name: 'otto' },
        { kind: 'User', name: 'lena' },
      ]),
      binding('contractors', 'viewer', ['lab'], [{ kind: 'Email', provider: 'google', name: 'contractor@example.com' }], {
        expiresAt: iso(-3 * DAY),
        expired: true,
      }),
      binding('ghost-admin', 'admin', ['lab'], [{ kind: 'User', name: 'ghost' }], { warnings: ['no user ghost'] }),
    ],
    providers: [
      {
        id: 'google',
        displayName: 'Google',
        type: 'google',
        ready: true,
        reason: '',
        callbackURL: 'http://localhost:3000/auth/callback/google',
        restrictions: ['domains: example.com'],
        clientSecretExpires: null,
        clientSecretWarning: '',
        lastSignIn: iso(-5 * 3600_000),
      },
      {
        id: 'corp',
        displayName: 'Example Corp',
        type: 'entra',
        ready: false,
        reason: 'discovery failed: the issuer did not answer within 10s',
        callbackURL: 'http://localhost:3000/auth/callback/corp',
        restrictions: ['tenantID: 5b1d7c2a-3e4f-4a6b-8c9d-0e1f2a3b4c5d'],
        clientSecretExpires: iso(12 * DAY),
        clientSecretWarning: `expires in 12 days (${day(12 * DAY)})`,
        lastSignIn: null,
      },
      {
        id: 'github',
        displayName: 'GitHub',
        type: 'github',
        ready: true,
        reason: '',
        callbackURL: 'http://localhost:3000/auth/callback/github',
        restrictions: ['organizations: example'],
        clientSecretExpires: iso(-2 * DAY),
        clientSecretWarning: `expired on ${day(-2 * DAY)}`,
        lastSignIn: iso(-30 * DAY),
      },
    ],
    signIn: {
      codeValidForMinutes: 15,
      unaskedRefused: false,
      terminal: { enabled: false, maxDuration: '1h', idleTimeout: '15m' },
      ways: [
        { kind: 'local', secondFactor: 'required', askedAgain: 'code' },
        { kind: 'provider', provider: 'google', displayName: 'Google', secondFactor: 'unseen', notAsked: 'provider' },
        { kind: 'provider', provider: 'corp', displayName: 'Example Corp', secondFactor: 'required', maxAuthAge: '15m', askedAgain: 'sign_in' },
        { kind: 'token', secondFactor: 'none', notAsked: 'shared_token' },
      ],
    },
    onlyManager: false,
    tests: {
      google: {
        at: iso(-60_000),
        provider: 'google',
        passed: true,
        subject: CAROL_SUBJECT,
        displayName: 'Carol Example',
        username: 'carol@example.com',
        email: 'carol@example.com',
        emailVerified: true,
        groups: [],
        groupsTotal: 0,
        mfa: false,
        amr: ['pwd'],
        checks: [
          { name: 'issuer', passed: true, detail: 'https://accounts.google.com' },
          { name: 'nonce', passed: true },
          { name: 'domains', passed: true, detail: 'hd example.com in domains [example.com]' },
        ],
        matches: [],
        permissions: {},
        warnings: [],
      },
      github: {
        at: iso(-120_000),
        provider: 'github',
        passed: false,
        code: 'restricted',
        subject: '583231',
        displayName: 'Dave Example',
        username: 'dave',
        email: '',
        emailVerified: false,
        groups: ['example', 'example/platform', 'example/storage'],
        groupsTotal: 140,
        mfa: false,
        checks: [{ name: 'organizations', passed: false, detail: 'example (ID 1001): membership pending' }],
        matches: ['github-platform'],
        permissions: { lab: ['inventory.read'] },
        warnings: ['GitHub sent 140 teams; the first 100 are shown'],
      },
    },
  };
}

/** uma, a user-admin without inventory roles, for the sign-in side of the fake. */
const UMA: MockUser = {
  name: 'uma',
  displayName: 'Uma Example',
  method: 'local',
  password: 'uma-password-1',
  totp: '123456',
  recoveryCodes: [],
  mustChangePassword: false,
  disabled: false,
  roles: [{ role: 'user-admin', namespaces: [ALL_NAMESPACES], bindings: ['access-admins'] }],
};

/** Adds the users the administration fake knows to the sign-in fake (uma). */
export function addAdminUsers(state: MockState): void {
  if (!state.auth.users.some((u) => u.name === UMA.name)) state.auth.users.push({ ...UMA, roles: [...UMA.roles] });
}

/** Other people's sessions: bob, otto twice, and an API token. */
export function otherSessions(): MockSession[] {
  const session = (n: number, user: string | undefined, method: 'local' | 'token' | 'oidc', address: string, ageMin: number): MockSession => ({
    principal: user
      ? { name: `user:${user}`, kind: 'User', user, method, mfa: true, authTime: iso(-ageMin * 60_000) }
      : { name: 'token:viewer', kind: 'Token', method: 'token', mfa: false, authTime: iso(-ageMin * 60_000) },
    roles: [],
    ended: null,
    page: '',
    info: {
      name: `s-01jother${String(n).padStart(16, '0')}`,
      user,
      method,
      provider: method === 'oidc' ? 'google' : undefined,
      createdAt: iso(-ageMin * 60_000),
      lastActivityAt: iso(-(ageMin / 4) * 60_000),
      idleExpiresAt: iso(10 * 60_000),
      expiresAt: iso((8 * 60 - ageMin) * 60_000),
      address,
      current: false,
    },
  });
  return [
    session(1, 'bob', 'local', '198.51.100.20', 40),
    session(2, 'otto', 'local', '198.51.100.31', 90),
    session(3, 'otto', 'local', '203.0.113.8', 10),
    session(4, undefined, 'token', '192.0.2.77', 5),
  ];
}

const ROLE_PERMS: Record<Role, Permission[]> = Object.fromEntries(
  ROLES.map((r) => [r, permissionsOf([{ role: r, namespaces: [ALL_NAMESPACES] }])[ALL_NAMESPACES] ?? []]),
) as Record<Role, Permission[]>;

const NAME_RE = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;
const OBJECT_RE = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/;

const nsText = (ns: string) => (ns === ALL_NAMESPACES ? 'all namespaces' : `namespace ${ns}`);

const API = '*/api/v1';

/** The handlers of the administration routes, over the sign-in state of state.auth. */
export function adminHandlers(state: MockState, admin: MockAdmin): HttpHandler[] {
  const record = async (request: Request) => {
    const url = new URL(request.url);
    let body: unknown = undefined;
    if (request.method !== 'GET' && request.method !== 'DELETE') {
      const text = await request.clone().text();
      body = text ? (JSON.parse(text) as unknown) : undefined;
    }
    const recorded: RecordedRequest = { method: request.method, path: url.pathname + url.search, body };
    state.requests.push(recorded);
    return { body, recorded };
  };
  /** Records, checks CSRF and credentials, and the permission: an error answer, or the body and caller. */
  const accept = async (request: Request, perm: Permission) => {
    const { body, recorded } = await record(request);
    const refused = csrfGuard(state.auth, request, recorded);
    if (refused) return { denied: refused, body, caller: null };
    const c = authenticate(state.auth, request);
    if (c instanceof Response) return { denied: c, body, caller: null };
    if (perm === 'access.manage' && c.principal.kind !== 'User') {
      return {
        denied: apiError(403, 'forbidden', 'access is changed by a signed-in person with access.manage, not by a shared token', {
          permission: perm,
          namespace: ALL_NAMESPACES,
        }),
        body,
        caller: null,
      };
    }
    if (!callerCan(c, perm, ALL_NAMESPACES)) {
      const what = perm === 'access.manage' ? 'changing access needs access.manage (role user-admin)' : 'reading access needs access.read (role user-admin)';
      return { denied: apiError(403, 'forbidden', what, { permission: perm, namespace: ALL_NAMESPACES }), body, caller: null };
    }
    return { denied: null, body, caller: c };
  };

  const findUser = (name: string) => admin.users.find((u) => u.name === name);
  const findBinding = (name: string) => admin.bindings.find((b) => b.name === name && b.source !== 'configuration') ?? admin.bindings.find((b) => b.name === name);
  const live = (b: RoleBinding) => !b.expired;
  const names = (b: RoleBinding, u: User) =>
    b.subjects.some(
      (s) =>
        (s.kind === 'User' && s.name === u.name) ||
        (s.kind === 'Subject' && u.type === 'External' && s.provider === u.provider && s.name === u.subject),
    );

  /** What the bindings give a user outside a sign-in. */
  const rolesOf = (u: User, bindings = admin.bindings): RoleGrant[] => {
    const out: RoleGrant[] = [];
    for (const b of bindings) {
      if (!live(b) || !names(b, u)) continue;
      const g = out.find((x) => x.role === b.role && x.namespaces.join() === b.namespaces.join());
      if (g) g.bindings = [...(g.bindings ?? []), b.name];
      else out.push({ role: b.role, namespaces: [...b.namespaces], bindings: [b.name] });
    }
    return out;
  };
  const shown = (u: User): User => ({ ...u, roles: rolesOf(u) });

  /** Rule 1 and 5: the caller holds every permission of grants. */
  const covers = (c: Caller, grants: Pick<RoleGrant, 'role' | 'namespaces'>[]) => {
    for (const g of grants) {
      for (const perm of ROLE_PERMS[g.role]) {
        for (const ns of g.namespaces) {
          if (callerCan(c, perm, ns)) continue;
          return apiError(403, 'escalation', `this would give ${perm} in ${nsText(ns)}, which you do not hold there`, {
            permission: perm,
            namespace: ns,
          });
        }
      }
    }
    return null;
  };
  /** Rule 2: a binding that names the caller. */
  const selfGrant = (c: Caller, b: Pick<RoleBinding, 'name' | 'subjects'> | undefined) =>
    b && b.subjects.some((s) => s.kind === 'User' && s.name === c.principal.user)
      ? apiError(403, 'self_grant', `binding ${b.name} names you; another user-admin must change it`)
      : null;
  /** Rule 3: some enabled user keeps access.manage. */
  const managers = (bindings: RoleBinding[], users: User[]) =>
    bindings.some(
      (b) =>
        live(b) &&
        b.role === 'user-admin' &&
        ((b.source === 'configuration' && b.subjects.some((s) => s.kind !== 'User')) ||
          users.some((u) => !u.disabled && names(b, u))),
    );
  const lastUserAdmin = (bindingsAfter: RoleBinding[], usersAfter: User[]) =>
    managers(admin.bindings, admin.users) && !managers(bindingsAfter, usersAfter)
      ? apiError(409, 'last_user_admin', 'after this change no enabled user would hold access.manage; give another user user-admin first')
      : null;
  const reasonProblem = (reason: unknown) => {
    const n = typeof reason === 'string' ? [...reason.trim()].length : 0;
    return n < 3 || n > 500 ? apiError(422, 'invalid', 'reason: 3 to 500 characters') : null;
  };
  /** A password or MFA reset: not of oneself, a local user, and no escalation (rule 5). */
  const resettable = (c: Caller, u: User | undefined, name: string) => {
    if (!u) return apiError(404, 'not_found', `no user ${name}`);
    if (u.name === c.principal.user) {
      return apiError(403, 'forbidden', 'you cannot reset your own credentials; change your password or authenticator in your account');
    }
    if (u.type !== 'Local') return apiError(422, 'invalid', `${name} signs in at ${u.provider}; its credentials are the provider's`);
    return covers(c, rolesOf(u));
  };
  const endSessionsOf = (name: string) => {
    state.auth.sessions = state.auth.sessions.filter((s) => s.principal.user !== name);
  };
  const warningsOf = (b: Pick<RoleBinding, 'subjects'>) =>
    b.subjects.flatMap((s) =>
      s.kind === 'User' && !findUser(s.name)
        ? [`no user ${s.name}`]
        : s.kind !== 'User' && !admin.providers.some((p) => p.id === s.provider)
          ? [`provider ${s.provider ?? ''} is not configured`]
          : [],
    );
  /** As the API: a binding written through it names users that exist (422 unknown_user). */
  const unknownUser = (b: Pick<RoleBindingCreate, 'subjects'>) => {
    const s = b.subjects.find((x) => x.kind === 'User' && !findUser(x.name));
    return s ? apiError(422, 'unknown_user', `no user ${s.name}: a binding through the API names users that exist; make the user first`) : null;
  };
  const specProblem = (b: Partial<RoleBindingCreate>) => {
    if (!b.role || !ROLES.includes(b.role)) return apiError(422, 'invalid', 'role: must be viewer, operator, admin or user-admin');
    if (!b.namespaces?.length) return apiError(422, 'invalid', 'namespaces: at least one');
    if (b.role === 'user-admin' && (b.namespaces.length !== 1 || b.namespaces[0] !== ALL_NAMESPACES)) {
      return apiError(422, 'invalid', 'namespaces: user-admin applies to all namespaces: namespaces must be ["*"]');
    }
    if (!b.subjects?.length) return apiError(422, 'invalid', 'subjects: at least one');
    return null;
  };
  const yamlOf = (b: RoleBinding) =>
    [
      'apiVersion: auth.meshi.zhurko.de/v1alpha1',
      'kind: MeshiRoleBinding',
      'metadata:',
      `  name: ${b.name}`,
      '  namespace: meshi-system',
      'spec:',
      `  role: ${b.role}`,
      `  namespaces: [${b.namespaces.map((n) => (n === ALL_NAMESPACES ? '"*"' : n)).join(', ')}]`,
      '  subjects:',
      ...b.subjects.flatMap((s) => [`    - kind: ${s.kind}`, ...(s.provider ? [`      provider: ${s.provider}`] : []), `      name: ${s.name}`]),
      ...(b.description ? [`  description: ${b.description}`] : []),
      ...(b.expiresAt ? [`  expiresAt: "${b.expiresAt}"`] : []),
      '',
    ].join('\n');
  const noContent = () => new HttpResponse(null, { status: 204 });

  return [
    http.get(`${API}/users`, async ({ request }) => {
      const { denied, caller } = await accept(request, 'access.read');
      if (denied) return denied;
      const only = admin.onlyManager && callerCan(caller, 'access.manage', ALL_NAMESPACES);
      return HttpResponse.json({ items: admin.users.map(shown), ...(only ? { onlyManager: true } : {}) });
    }),

    http.get(`${API}/auth/settings`, async ({ request }) => {
      const { denied } = await accept(request, 'access.read');
      return denied ?? HttpResponse.json(admin.signIn);
    }),

    http.post(`${API}/users`, async ({ request }) => {
      const { denied, body, caller } = await accept(request, 'access.manage');
      if (denied) return denied;
      const b = (body ?? {}) as UserCreate;
      if (!b.name || !NAME_RE.test(b.name) || b.name.length > 63) {
        return apiError(422, 'invalid', `name: "${b.name ?? ''}" is not a DNS-1123 label of at most 63 characters`);
      }
      if (findUser(b.name)) return apiError(409, 'conflict', `a user named ${b.name} exists`);
      // Rule 5: bindings may name the user already (a user deleted and made again).
      const fresh = local(b.name, b.displayName ?? '', {
        email: b.email ?? '',
        state: 'PendingPasswordChange',
        mfa: false,
        recoveryCodesLeft: 0,
        passwordMustChange: true,
        lastSignIn: null,
        createdBy: caller.principal.name,
      });
      const no = covers(caller, rolesOf(fresh)) ?? factorProblem(state.auth, request, caller);
      if (no) return no;
      admin.users.push(fresh);
      return HttpResponse.json({ user: shown(fresh), temporaryPassword: TEMPORARY_PASSWORD, expiresAt: iso(DAY) }, { status: 201 });
    }),

    http.patch(`${API}/users/:name`, async ({ request, params }) => {
      const { denied, body, caller } = await accept(request, 'access.manage');
      if (denied) return denied;
      const u = findUser(String(params.name));
      if (!u) return apiError(404, 'not_found', `no user ${String(params.name)}`);
      const p = (body ?? {}) as UserPatch;
      // Disabling and enabling need a reason, as the API.
      const noReason = p.disabled !== undefined ? reasonProblem(p.reason) : null;
      if (noReason) return noReason;
      const unproved = p.disabled === false && u.disabled ? factorProblem(state.auth, request, caller) : null;
      if (unproved) return unproved;
      if (p.disabled !== undefined && p.disabled !== u.disabled) {
        if (p.disabled) {
          const no = lastUserAdmin(admin.bindings, admin.users.map((x) => (x === u ? { ...x, disabled: true } : x)));
          if (no) return no;
        }
        u.disabled = p.disabled;
        u.state = p.disabled ? 'Disabled' : 'Active';
        if (p.disabled) endSessionsOf(u.name);
      }
      if (p.displayName !== undefined) u.displayName = p.displayName;
      if (p.email !== undefined) u.email = p.email;
      u.resourceVersion = String(Number(u.resourceVersion) + 1);
      return HttpResponse.json(shown(u));
    }),

    http.delete(`${API}/users/:name`, async ({ request, params }) => {
      const { denied, caller } = await accept(request, 'access.manage');
      if (denied) return denied;
      const u = findUser(String(params.name));
      if (!u) return apiError(404, 'not_found', `no user ${String(params.name)}`);
      // Their provider signs them in anew after that.
      const keptOut = u.type === 'External' && (u.state === 'Disabled' || u.state === 'Inactive');
      const no =
        reasonProblem(new URL(request.url).searchParams.get('reason')) ??
        lastUserAdmin(admin.bindings, admin.users.filter((x) => x !== u)) ??
        (keptOut ? factorProblem(state.auth, request, caller) : null);
      if (no) return no;
      admin.users = admin.users.filter((x) => x !== u);
      endSessionsOf(u.name);
      return noContent();
    }),

    http.post(`${API}/users/:name/password-reset`, async ({ request, params }) => {
      const { denied, body, caller } = await accept(request, 'access.manage');
      if (denied) return denied;
      const b = (body ?? {}) as { reason?: string; resetMFA?: boolean };
      const u = findUser(String(params.name));
      const no = reasonProblem(b.reason) ?? resettable(caller, u, String(params.name)) ?? factorProblem(state.auth, request, caller);
      if (no) return no;
      if (!u) return apiError(404, 'not_found', `no user ${String(params.name)}`);
      u.state = 'PendingPasswordChange';
      u.passwordMustChange = true;
      if (b.resetMFA) {
        u.mfa = false;
        u.recoveryCodesLeft = 0;
      }
      endSessionsOf(u.name);
      return HttpResponse.json({ temporaryPassword: TEMPORARY_PASSWORD, expiresAt: iso(DAY) });
    }),

    http.post(`${API}/users/:name/:action`, async ({ request, params }) => {
      const action = String(params.action);
      if (!['mfa-reset', 'unlock', 'reactivate', 'sign-out'].includes(action)) return undefined;
      const { denied, body, caller } = await accept(request, 'access.manage');
      if (denied) return denied;
      const u = findUser(String(params.name));
      const reason = (body as { reason?: string } | undefined)?.reason;
      const no =
        reasonProblem(reason) ??
        (action === 'mfa-reset' ? resettable(caller, u, String(params.name)) : null) ??
        (action === 'mfa-reset' || action === 'reactivate' ? factorProblem(state.auth, request, caller) : null);
      if (no) return no;
      if (!u) return apiError(404, 'not_found', `no user ${String(params.name)}`);
      switch (action) {
        case 'mfa-reset':
          u.mfa = false;
          u.recoveryCodesLeft = 0;
          u.state = 'PendingPasswordChange';
          u.passwordMustChange = true;
          endSessionsOf(u.name);
          return HttpResponse.json({ temporaryPassword: TEMPORARY_PASSWORD, expiresAt: iso(DAY) });
        case 'unlock':
          if (u.state === 'Locked') u.state = 'Active';
          u.lockedUntil = null;
          break;
        case 'reactivate':
          if (u.state === 'Inactive') u.state = 'Active';
          break;
        case 'sign-out':
          endSessionsOf(u.name);
          break;
      }
      return noContent();
    }),

    http.get(`${API}/rolebindings`, async ({ request }) => {
      const { denied } = await accept(request, 'access.read');
      return denied ?? HttpResponse.json({ items: admin.bindings.map((b) => ({ ...b })) });
    }),

    http.get(`${API}/rolebindings/:name`, async ({ request, params }) => {
      const { denied } = await accept(request, 'access.read');
      if (denied) return denied;
      const b = findBinding(String(params.name));
      if (!b) return apiError(404, 'not_found', `no role binding ${String(params.name)}`);
      return HttpResponse.json({ ...b, yaml: yamlOf(b) });
    }),

    http.post(`${API}/rolebindings`, async ({ request }) => {
      const { denied, body, caller } = await accept(request, 'access.manage');
      if (denied) return denied;
      const b = (body ?? {}) as RoleBindingCreate;
      if (!b.name || !OBJECT_RE.test(b.name)) return apiError(422, 'invalid', `name: "${b.name ?? ''}" is not a valid name`);
      const bad = specProblem(b);
      if (bad) return bad;
      if (admin.bindings.some((x) => x.source === 'configuration' && x.name === b.name)) {
        return apiError(409, 'conflict', `the name ${b.name} is taken by a binding of the configuration`);
      }
      if (admin.bindings.some((x) => x.name === b.name)) return apiError(409, 'conflict', `a role binding named ${b.name} exists`);
      const no = unknownUser(b) ?? selfGrant(caller, b) ?? covers(caller, [b]) ?? factorProblem(state.auth, request, caller);
      if (no) return no;
      const made = binding(b.name, b.role, b.namespaces, b.subjects, {
        description: b.description ?? '',
        expiresAt: b.expiresAt ?? null,
        warnings: warningsOf(b),
      });
      admin.bindings.push(made);
      return HttpResponse.json(made, { status: 201 });
    }),

    http.put(`${API}/rolebindings/:name`, async ({ request, params }) => {
      const { denied, body, caller } = await accept(request, 'access.manage');
      if (denied) return denied;
      const before = findBinding(String(params.name));
      if (!before) return apiError(404, 'not_found', `no role binding ${String(params.name)}`);
      if (before.source === 'configuration') {
        return apiError(409, 'conflict', `binding ${before.name} is part of the configuration (auth.yaml); change it there`);
      }
      const b = (body ?? {}) as RoleBindingUpdate;
      if (b.resourceVersion !== before.resourceVersion) {
        return apiError(409, 'conflict', `role binding ${before.name} changed since it was read; read it again`);
      }
      const bad = specProblem(b) ?? unknownUser(b);
      if (bad) return bad;
      const after: RoleBinding = {
        ...before,
        role: b.role,
        namespaces: b.namespaces,
        subjects: b.subjects,
        description: b.description ?? '',
        expiresAt: b.expiresAt ?? null,
        expired: false,
        warnings: warningsOf(b),
        source: 'api',
        resourceVersion: String(Number(before.resourceVersion) + 1),
      };
      const no =
        selfGrant(caller, before) ??
        selfGrant(caller, after) ??
        covers(caller, [before]) ??
        covers(caller, [after]) ??
        lastUserAdmin(admin.bindings.map((x) => (x === before ? after : x)), admin.users) ??
        factorProblem(state.auth, request, caller);
      if (no) return no;
      admin.bindings = admin.bindings.map((x) => (x === before ? after : x));
      return HttpResponse.json(after);
    }),

    http.delete(`${API}/rolebindings/:name`, async ({ request, params }) => {
      const { denied, caller } = await accept(request, 'access.manage');
      if (denied) return denied;
      const before = findBinding(String(params.name));
      if (!before) return apiError(404, 'not_found', `no role binding ${String(params.name)}`);
      if (before.source === 'configuration') {
        return apiError(409, 'conflict', `binding ${before.name} is part of the configuration (auth.yaml); change it there`);
      }
      const no = selfGrant(caller, before) ?? lastUserAdmin(admin.bindings.filter((x) => x !== before), admin.users);
      if (no) return no;
      admin.bindings = admin.bindings.filter((x) => x !== before);
      return noContent();
    }),

    http.get(`${API}/roles`, async ({ request }) => {
      const { recorded } = await record(request);
      csrfGuard(state.auth, request, recorded);
      const c = authenticate(state.auth, request);
      if (c instanceof Response) return c;
      const items: RoleDefinition[] = ROLES.map((r) => ({ name: r, permissions: ROLE_PERMS[r], allNamespacesOnly: r === 'user-admin' }));
      return HttpResponse.json({ items });
    }),

    http.get(`${API}/identity-providers`, async ({ request }) => {
      const { denied } = await accept(request, 'access.read');
      return denied ?? HttpResponse.json({ items: admin.providers });
    }),

    http.get(`${API}/identity-providers/:id/test`, async ({ request, params }) => {
      const { denied } = await accept(request, 'access.manage');
      if (denied) return denied;
      const t = admin.tests[String(params.id)];
      return t ? HttpResponse.json(t) : apiError(404, 'not_found', `no test sign-in at ${String(params.id)} in this session`);
    }),

    // Every user's sessions with access.read; one's own otherwise (as mockAuth).
    http.get(`${API}/sessions`, async ({ request }) => {
      const { recorded } = await record(request);
      csrfGuard(state.auth, request, recorded);
      const c = authenticate(state.auth, request);
      if (c instanceof Response) return c;
      const user = new URL(request.url).searchParams.get('user');
      const current = c.session ? [{ ...c.session.info, current: true }] : [];
      // Sessions that ended (a disabled or deleted user, changed
      // credentials) are left out, as the API does until the clean-up.
      const others = state.auth.sessions.filter((s) => s !== c.session && !s.ended).map((s) => ({ ...s.info, current: false }));
      let items = callerCan(c, 'access.read', ALL_NAMESPACES)
        ? [...current, ...others]
        : c.principal.kind === 'User'
          ? [...current, ...others.filter((s) => s.user === c.principal.user)]
          : current;
      if (user) items = items.filter((s) => s.user === user);
      return HttpResponse.json({ items });
    }),

    http.delete(`${API}/sessions/:name`, async ({ request, params }) => {
      const { recorded } = await record(request);
      const refused = csrfGuard(state.auth, request, recorded);
      if (refused) return refused;
      const c = authenticate(state.auth, request);
      if (c instanceof Response) return c;
      const name = String(params.name);
      if (c.session?.info.name === name) {
        state.auth.cookie = null;
        return noContent();
      }
      const i = state.auth.sessions.findIndex((s) => s.info.name === name);
      const s = state.auth.sessions[i];
      if (!s) return apiError(404, 'not_found', `no session ${name}`);
      const own = c.principal.kind === 'User' && s.principal.user === c.principal.user;
      if (!own && !callerCan(c, 'access.manage', ALL_NAMESPACES)) {
        return callerCan(c, 'access.read', ALL_NAMESPACES)
          ? apiError(403, 'forbidden', "ending other people's sessions needs access.manage", { permission: 'access.manage', namespace: ALL_NAMESPACES })
          : apiError(404, 'not_found', `no session ${name}`);
      }
      state.auth.sessions.splice(i, 1);
      return noContent();
    }),
  ];
}

/**
 * GET /api/v1/info as the mock API answers it, with auth.belowFloor for
 * principals with access.read (the settings page lists it).
 */
export function infoWithBelowFloor(state: MockState, belowFloor: BelowFloor[]): HttpHandler {
  return http.get(`${API}/info`, ({ request }) => {
    const c = authenticate(state.auth, request);
    if (c instanceof Response) return c;
    const access = callerCan(c, 'access.read', ALL_NAMESPACES);
    const methods = state.auth.methods;
    return HttpResponse.json({
      ...baseInfo(),
      role: highestRole(c),
      readOnly: !callerCan(c, 'hosts.operate', ALL_NAMESPACES) && !callerCan(c, 'access.manage', ALL_NAMESPACES),
      principal: c.principal,
      auth: {
        sessions: methods?.sessions ?? false,
        methods: [
          ...(methods?.tokens !== false ? ['token'] : []),
          ...(methods?.local ? ['local'] : []),
          ...(methods?.identityProviders.length ? ['oidc'] : []),
        ],
        ...(access ? { belowFloor } : {}),
      },
    });
  });
}

/**
 * GET /api/v1/session with access.read but without access.manage. No role
 * gives that (user-admin holds both), but the pages gate reading and
 * changing apart, and this shows the reading half.
 */
export function accessReadOnly(state: MockState): HttpHandler {
  return http.get(`${API}/session`, ({ request }) => {
    const c = authenticate(state.auth, request);
    if (c instanceof Response) return c;
    const permissions = permissionsOf(c.roles);
    permissions[ALL_NAMESPACES] = (permissions[ALL_NAMESPACES] ?? []).filter((p) => p !== 'access.manage');
    return HttpResponse.json({ principal: c.principal, session: c.session?.info ?? null, permissions, roles: c.roles });
  });
}

export interface RenderAdminOptions extends RenderAppOptions {
  admin?: MockAdmin;
  /** Sessions of other people in state.auth.sessions (otherSessions()); default true. */
  others?: boolean;
}

/**
 * Renders the app at an administration page, signed in as alice (or
 * signedInAs) with the administration fake. Handlers in overrides come
 * first.
 */
export function renderAdmin({ admin = createMockAdmin(), others = true, state = createMockState(), ...opts }: RenderAdminOptions = {}) {
  addAdminUsers(state);
  if (others && state.auth.sessions.length === 0) state.auth.sessions = otherSessions();
  const signedInAs = opts.token !== undefined && opts.signedInAs === undefined ? undefined : (opts.signedInAs ?? 'alice');
  const r = renderApp({
    path: '/admin/users',
    ...opts,
    signedInAs,
    state,
    overrides: [...(opts.overrides ?? []), ...adminHandlers(state, admin)],
  });
  return { ...r, admin };
}
