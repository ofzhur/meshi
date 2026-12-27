// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The administration part of the API (design section 10.1): users, role
// bindings, every user's sessions, the identity providers and their test
// sign-in, and the roles. Reading needs access.read, changing
// access.manage (role user-admin); the API decides, the pages only hide
// what it would refuse.

import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';
import { useMemo } from 'react';
import { useApi } from '../auth/auth-context';
import { ApiError, type ApiClient } from './client';
import { qk } from './keys';
import type { Permission, PermissionMap, Role, RoleGrant, SessionList } from './types';

/** Local: a password and TOTP kept by meshi. External: signs in at an identity provider. */
export type UserType = 'Local' | 'External';

/** The states of a user (MeshiUser status.state). */
export const USER_STATES = ['Active', 'Locked', 'Disabled', 'Inactive', 'PendingPasswordChange', 'NoCredentials'] as const;
export type UserState = (typeof USER_STATES)[number];

/** A user of meshi (GET /api/v1/users): local, or of an identity provider. */
export interface User {
  name: string;
  type: UserType;
  displayName: string;
  /** A local user's contact address, or the email pinned by an Email binding. */
  email: string;
  /** One of UserState (others may come). */
  state: string;
  /** The identity provider's ID; "" for local users. */
  provider: string;
  /** The user name the provider sent at the last sign-in; "" for local users. */
  username: string;
  /** The provider's stable subject of a provider user, when the API sends it. */
  subject?: string;
  disabled: boolean;
  /** A local user has TOTP. */
  mfa: boolean;
  recoveryCodesLeft: number;
  lastSignIn: string | null;
  lockedUntil: string | null;
  /** The password is temporary: the user chooses a new one at the next sign-in. */
  passwordMustChange: boolean;
  /** What the bindings that name the user give (Group bindings count only at sign-in). */
  roles: RoleGrant[];
  /**
   * Who made the user: a principal name ("user:alice"), "meshi" for the
   * first administrator (bootstrap), or "" for one made at sign-in or with
   * kubectl.
   */
  createdBy: string;
  resourceVersion: string;
}

export interface UserList {
  items: User[];
  /** The caller is the only person who can manage access, as far as meshi can tell; absent for everybody else. */
  onlyManager?: boolean;
}

/**
 * One way to sign in, and what stands there against a stolen password or
 * session (GET /api/v1/auth/settings).
 */
export interface SignInWay {
  kind: 'local' | 'provider' | 'token';
  /** A provider's ID and name. */
  provider?: string;
  displayName?: string;
  /**
   * required: nobody signs in without one; optional: who has one uses it, or
   * its provider tells of it; unseen: the provider does not tell; none.
   */
  secondFactor: 'required' | 'optional' | 'unseen' | 'none';
  /** Where the second factor of local users is off: --sign-in=password (flag), or auth.yaml (file). */
  turnedOff?: 'flag' | 'file';
  /** How old a sign-in at the provider may be, as "12h"; absent for any age. */
  maxAuthAge?: string;
  /** maxAuthAge is longer than codeValidFor. While meshi gives terminals, nobody is asked there then. */
  answersUnasked?: boolean;
  /** How people prove their second factor again before a change of access; absent when nobody can. */
  askedAgain?: 'code' | 'sign_in';
  /** Why people are not asked: all of them without askedAgain, else those of whom it is true. */
  notAsked?: string;
}

/** What stands against a stolen password or session, for each way to sign in that is on. */
export interface SignInSettings {
  /** sessions.codeValidFor, in minutes. */
  codeValidForMinutes: number;
  /** Who cannot prove a second factor again is refused changes of access, too. */
  unaskedRefused: boolean;
  ways: SignInWay[];
  /** Absent in an older meshi's answer, which gives none. */
  terminal?: TerminalSettings;
}

/** The terminals on hosts (terminal of auth.yaml), as "1h" and "15m". */
export interface TerminalSettings {
  enabled: boolean;
  maxDuration: string;
  idleTimeout: string;
}

/** POST /api/v1/users: a new local user. */
export interface UserCreate {
  name: string;
  displayName?: string;
  email?: string;
}

/** A password made by meshi, shown once. */
export interface TemporaryPassword {
  temporaryPassword: string;
  /** When it stops working if the user has not changed it. */
  expiresAt: string;
}

export interface UserCreated extends TemporaryPassword {
  user: User;
}

export interface UserPatch {
  displayName?: string;
  email?: string;
  disabled?: boolean;
  /** Recorded in the audit log; required with disabled. */
  reason?: string;
}

/** The changes to a user that answer 204 and take a reason. */
export type UserAction = 'unlock' | 'reactivate' | 'sign-out';

export const SUBJECT_KINDS = ['User', 'Group', 'Email', 'Subject'] as const;
export type SubjectKind = (typeof SUBJECT_KINDS)[number];

/** Who a binding names: a user by name, or a provider's group, verified email or subject. */
export interface Subject {
  kind: SubjectKind;
  /** The identity provider's ID; for Group, Email and Subject only. */
  provider?: string;
  name: string;
}

/** Where a binding comes from: meshi's API, auth.yaml, or kubectl (a field manager other than meshi). */
export type BindingSource = 'api' | 'configuration' | 'kubernetes';

/** What a binding gives, as sent to the API. */
export interface RoleBindingSpec {
  role: Role;
  /** ["*"] for all namespaces, or names. */
  namespaces: string[];
  subjects: Subject[];
  description?: string;
  /** From this time on the binding gives nothing; null or absent: never. */
  expiresAt?: string | null;
}

export interface RoleBindingCreate extends RoleBindingSpec {
  name: string;
}

export interface RoleBindingUpdate extends RoleBindingSpec {
  /** The version that was read: a binding changed since answers 409. */
  resourceVersion: string;
}

/** A role binding (GET /api/v1/rolebindings). */
export interface RoleBinding {
  name: string;
  role: Role;
  description: string;
  /** One of BindingSource (others may come). */
  source: string;
  namespaces: string[];
  subjects: Subject[];
  expiresAt: string | null;
  /** expiresAt has passed: the binding gives nothing. */
  expired: boolean;
  /** Unknown provider, unknown user, … */
  warnings: string[];
  resourceVersion: string;
  /** The binding as a MeshiRoleBinding manifest; only from GET /api/v1/rolebindings/{name}. */
  yaml?: string;
}

export interface RoleBindingList {
  items: RoleBinding[];
}

/** A built-in role (GET /api/v1/roles). */
export interface RoleDefinition {
  name: Role;
  permissions: Permission[];
  /** user-admin: bindings of the role must name all namespaces. */
  allNamespacesOnly: boolean;
}

export interface RoleList {
  items: RoleDefinition[];
}

/** An identity provider of auth.yaml, as meshi runs it (GET /api/v1/identity-providers). */
export interface ProviderStatus {
  id: string;
  displayName: string;
  /** The preset: google, github, entra, gitlab, okta, keycloak or oidc. */
  type: string;
  /** Discovery worked and the client secret is there. */
  ready: boolean;
  /** Why it is not ready; "" when it is. */
  reason: string;
  /** The redirect URI to register at the provider. */
  callbackURL: string;
  /** The restrictions of auth.yaml, as "domains: example.com". */
  restrictions: string[];
  /** clientSecretExpires of auth.yaml; null when not set. */
  clientSecretExpires: string | null;
  /** The server's note on it ("expires in 12 days"); "" when none. */
  clientSecretWarning: string;
  /** The newest sign-in of the provider's users. */
  lastSignIn: string | null;
}

export interface ProviderList {
  items: ProviderStatus[];
}

/** One check of a test sign-in. */
export interface TestCheck {
  /** "issuer", "nonce", "domains", … */
  name: string;
  passed: boolean;
  /** What was compared, without secrets. */
  detail?: string;
}

/**
 * What a test sign-in found (GET /api/v1/identity-providers/{id}/test):
 * who the person is to meshi, which checks passed, and what the bindings
 * would give. Kept in the tester's session for 15 minutes.
 */
export interface ProviderTestResult {
  at: string;
  provider: string;
  /** Every check passed: the person could sign in, if a binding matched. */
  passed: boolean;
  /** The sign-in error code when a check failed (restricted, mfa_required, …). */
  code?: string;
  subject?: string;
  displayName?: string;
  username?: string;
  email?: string;
  emailVerified?: boolean;
  /** The first 100 groups. */
  groups?: string[];
  /** How many groups the provider sent. */
  groupsTotal?: number;
  /** The provider's claims count as multi-factor authentication. */
  mfa?: boolean;
  amr?: string[];
  /** The authentication context class the provider reported (acr). */
  acr?: string;
  checks?: TestCheck[];
  /** The bindings that would match the person. */
  matches?: string[];
  /** What those bindings would give, by namespace ("*" for all). */
  permissions?: PermissionMap;
  /** Group overage, an unverified email, a renamed organization, … */
  warnings?: string[];
}

/** Query keys of the administration pages; adminKeys.all matches all of them. */
export const adminKeys = {
  all: ['admin'] as const,
  users: ['admin', 'users'] as const,
  bindings: ['admin', 'rolebindings'] as const,
  binding: (name: string) => ['admin', 'rolebindings', name] as const,
  sessionsAll: ['admin', 'sessions'] as const,
  /** Every user's sessions; user "" for all. */
  sessions: (user: string) => ['admin', 'sessions', user] as const,
  roles: ['admin', 'roles'] as const,
  providers: ['admin', 'identity-providers'] as const,
  signIn: ['admin', 'sign-in'] as const,
  providerTest: (id: string) => ['admin', 'identity-providers', id, 'test'] as const,
};

const seg = encodeURIComponent;

/** The administration routes of the API, on a client of the AuthProvider (its credentials and callbacks). */
export class AdminApi {
  readonly client: ApiClient;

  constructor(client: ApiClient) {
    this.client = client;
  }

  listUsers(signal?: AbortSignal) {
    return this.client.request<UserList>('GET', '/users', undefined, signal);
  }
  createUser(body: UserCreate) {
    return this.client.request<UserCreated>('POST', '/users', body);
  }
  patchUser(name: string, patch: UserPatch) {
    return this.client.request<User>('PATCH', `/users/${seg(name)}`, patch);
  }
  deleteUser(name: string, reason: string) {
    return this.client.request<void>('DELETE', `/users/${seg(name)}?reason=${seg(reason)}`);
  }
  /** A temporary password for the user, shown once; with resetMFA also removes TOTP. */
  resetPassword(name: string, reason: string, resetMFA: boolean) {
    return this.client.request<TemporaryPassword>('POST', `/users/${seg(name)}/password-reset`, { reason, resetMFA });
  }
  userAction(name: string, action: UserAction, reason: string) {
    return this.client.request<void>('POST', `/users/${seg(name)}/${action}`, { reason });
  }

  listBindings(signal?: AbortSignal) {
    return this.client.request<RoleBindingList>('GET', '/rolebindings', undefined, signal);
  }
  /** One binding, with its manifest (yaml). */
  getBinding(name: string, signal?: AbortSignal) {
    return this.client.request<RoleBinding>('GET', `/rolebindings/${seg(name)}`, undefined, signal);
  }
  createBinding(body: RoleBindingCreate) {
    return this.client.request<RoleBinding>('POST', '/rolebindings', body);
  }
  updateBinding(name: string, body: RoleBindingUpdate) {
    return this.client.request<RoleBinding>('PUT', `/rolebindings/${seg(name)}`, body);
  }
  deleteBinding(name: string) {
    return this.client.request<void>('DELETE', `/rolebindings/${seg(name)}`);
  }

  listRoles(signal?: AbortSignal) {
    return this.client.request<RoleList>('GET', '/roles', undefined, signal);
  }

  signInSettings(signal?: AbortSignal) {
    return this.client.request<SignInSettings>('GET', '/auth/settings', undefined, signal);
  }

  listProviders(signal?: AbortSignal) {
    return this.client.request<ProviderList>('GET', '/identity-providers', undefined, signal);
  }
  /** The caller's last test sign-in at the provider; null when there is none (404). */
  async providerTest(id: string, signal?: AbortSignal): Promise<ProviderTestResult | null> {
    try {
      return await this.client.request<ProviderTestResult>('GET', `/identity-providers/${seg(id)}/test`, undefined, signal);
    } catch (err) {
      if (err instanceof ApiError && err.status === 404) return null;
      throw err;
    }
  }
}

/** The path that starts a test sign-in at a provider; the callback returns to its page. */
export function testSignInPath(id: string): string {
  return `/auth/login/${seg(id)}?test=1`;
}

export function useAdminApi(): AdminApi {
  const client = useApi();
  return useMemo(() => new AdminApi(client), [client]);
}

/** Reads users, bindings and sessions again: a change of one shows in the others. */
function invalidateAccess(qc: QueryClient): Promise<unknown> {
  return Promise.all([
    qc.invalidateQueries({ queryKey: adminKeys.users }),
    qc.invalidateQueries({ queryKey: adminKeys.bindings }),
    qc.invalidateQueries({ queryKey: adminKeys.sessionsAll }),
    qc.invalidateQueries({ queryKey: qk.ownSessions }),
  ]);
}

export function useUsers(enabled = true) {
  const api = useAdminApi();
  return useQuery({ queryKey: adminKeys.users, queryFn: ({ signal }) => api.listUsers(signal), enabled });
}

/**
 * How long a mutation whose answer holds a temporary password stays in
 * the mutation cache once its dialog is gone: not at all. The page that
 * shows the password keeps it in its own state until that dialog closes.
 */
const SECRET_ANSWER_GC_TIME = 0;

/**
 * Creates a local user. The answer holds the temporary password: it is
 * shown once, and the mutation is dropped from the cache as soon as the
 * dialog that sent it closes.
 */
export function useCreateUser() {
  const api = useAdminApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (body: UserCreate) => api.createUser(body),
    onSuccess: () => invalidateAccess(qc),
    gcTime: SECRET_ANSWER_GC_TIME,
  });
}

export function usePatchUser() {
  const api = useAdminApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ name, patch }: { name: string; patch: UserPatch }) => api.patchUser(name, patch),
    onSuccess: () => invalidateAccess(qc),
  });
}

export function useDeleteUser() {
  const api = useAdminApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ name, reason }: { name: string; reason: string }) => api.deleteUser(name, reason),
    onSuccess: () => invalidateAccess(qc),
  });
}

/**
 * Resets a password; the answer, the temporary password, is shown once,
 * and the mutation is dropped from the cache when its dialog closes.
 */
export function useResetPassword() {
  const api = useAdminApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ name, reason, resetMFA }: { name: string; reason: string; resetMFA: boolean }) =>
      api.resetPassword(name, reason, resetMFA),
    onSuccess: () => invalidateAccess(qc),
    gcTime: SECRET_ANSWER_GC_TIME,
  });
}

/** Resets two-factor authentication, unlocks, reactivates, or ends every session of a user. */
export function useUserAction() {
  const api = useAdminApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ name, action, reason }: { name: string; action: UserAction; reason: string }) =>
      api.userAction(name, action, reason),
    onSuccess: () => invalidateAccess(qc),
  });
}

export function useRoleBindings(enabled = true) {
  const api = useAdminApi();
  return useQuery({ queryKey: adminKeys.bindings, queryFn: ({ signal }) => api.listBindings(signal), enabled });
}

/** One binding with its manifest; read when asked (View YAML). */
export function useRoleBinding(name: string | null) {
  const api = useAdminApi();
  return useQuery({
    queryKey: adminKeys.binding(name ?? ''),
    queryFn: ({ signal }) => api.getBinding(name ?? '', signal),
    enabled: name !== null,
  });
}

export function useCreateBinding() {
  const api = useAdminApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (body: RoleBindingCreate) => api.createBinding(body),
    onSuccess: () => invalidateAccess(qc),
  });
}

export function useUpdateBinding() {
  const api = useAdminApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ name, body }: { name: string; body: RoleBindingUpdate }) => api.updateBinding(name, body),
    onSuccess: (_b, { name }) => {
      qc.removeQueries({ queryKey: adminKeys.binding(name) });
      return invalidateAccess(qc);
    },
  });
}

export function useDeleteBinding() {
  const api = useAdminApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (name: string) => api.deleteBinding(name),
    onSuccess: (_v, name) => {
      qc.removeQueries({ queryKey: adminKeys.binding(name) });
      return invalidateAccess(qc);
    },
  });
}

export function useRoles() {
  const api = useAdminApi();
  return useQuery({ queryKey: adminKeys.roles, queryFn: ({ signal }) => api.listRoles(signal), staleTime: Infinity });
}

/** What stands against a stolen password or session, for each way to sign in. */
export function useSignInSettings() {
  const api = useAdminApi();
  return useQuery({ queryKey: adminKeys.signIn, queryFn: ({ signal }) => api.signInSettings(signal) });
}

export function useIdentityProviders(enabled = true) {
  const api = useAdminApi();
  return useQuery({ queryKey: adminKeys.providers, queryFn: ({ signal }) => api.listProviders(signal), enabled });
}

/** The caller's last test sign-in at a provider (null: none); read again when the tab gets the focus back. */
export function useProviderTest(id: string, enabled: boolean) {
  const api = useAdminApi();
  return useQuery({
    queryKey: adminKeys.providerTest(id),
    queryFn: ({ signal }) => api.providerTest(id, signal),
    enabled,
    refetchOnWindowFocus: 'always',
  });
}

/** Every user's sessions (access.read), or one user's. */
export function useSessions(user: string) {
  const client = useApi();
  return useQuery<SessionList>({
    queryKey: adminKeys.sessions(user),
    queryFn: ({ signal }) => client.listSessions(user || undefined, signal),
  });
}

/** Ends a session, the caller's own or (access.manage) anyone's. */
export function useEndAnySession() {
  const client = useApi();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (name: string) => client.endSession(name),
    onSuccess: () =>
      Promise.all([
        qc.invalidateQueries({ queryKey: adminKeys.sessionsAll }),
        qc.invalidateQueries({ queryKey: qk.ownSessions }),
      ]),
  });
}
