// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Words of the administration pages: roles, permissions, states and
// sources, and the API's refusals as sentences.

import type { ProviderStatus, RoleBinding, Subject, User } from '../../api/admin';
import { ApiError, errorMessage } from '../../api/client';
import { ALL_NAMESPACES, type Permission, type Role, type RoleGrant, type SessionInfo } from '../../api/types';
import type { Tone } from '../../components/ui/tones';

/** What each role allows (design section 4.2). */
export const ROLE_HELP: Record<Role, string> = {
  viewer: 'Reads the inventory: accounts, hosts, OS profiles and the summary.',
  operator:
    'Everything a viewer does, plus host actions without force, accepting hosts, acquiring hosts through the rescue system (which restarts them), reverse DNS, host labels, settings, prices and dates, archiving and restoring hosts, leaving servers alone and releasing held hosts, and account syncs.',
  admin: 'Everything an operator does, plus forced actions, deleting hosts, adding, changing and deleting accounts and OS profiles, and, where meshi gives terminals, a shell on the servers.',
  'user-admin': 'Manages users, role bindings and sessions, in all namespaces. Holds no inventory permission.',
};

/** What each permission allows (design section 4.1). */
export const PERMISSION_HELP: Record<Permission, string> = {
  'inventory.read': 'Read accounts, hosts, OS profiles (whole, their userdata included), the summary and the live updates',
  'hosts.operate': 'Run host actions without force: refresh, inspect, acquire, power on and off, reboot, reset; accept, acquire through the rescue system, set reverse DNS and leave a server alone with hosts.update; release with hosts.install',
  'hosts.update': 'Change host labels, maintenance, description, price and date; archive and restore hosts; with hosts.operate, accept hosts that are not acquired, acquire them through the rescue system, set reverse DNS and leave servers alone',
  'accounts.sync': 'Ask for an account sync',
  'hosts.install': 'Install an operating system on a server, decide what happens to its disks, and release held hosts',
  'hosts.force': 'Run host actions with force, and cancel operations, on hosts a cluster claimed',
  'hosts.shell': 'Open a terminal on a server, a shell as the user meshi logs in as, where terminals are on (terminal.enabled); takes a second factor from the last 15 minutes, or what sessions.codeValidFor says',
  'hosts.delete': 'Delete hosts from the inventory and the archive',
  'accounts.write': 'Add, change and delete accounts, and store their credentials; add, change and delete OS profiles',
  'access.read': 'See users, role bindings, sessions, identity providers and settings',
  'access.manage': "Create and change users and role bindings, reset credentials, end other people's sessions, test sign-in",
};

/** The permissions of each role, as the API's role table (GET /api/v1/roles says the same). */
export const ROLE_PERMISSIONS: Record<Role, readonly Permission[]> = {
  viewer: ['inventory.read'],
  operator: ['inventory.read', 'hosts.operate', 'hosts.update', 'accounts.sync', 'hosts.install'],
  admin: [
    'inventory.read',
    'hosts.operate',
    'hosts.update',
    'accounts.sync',
    'hosts.install',
    'hosts.force',
    'hosts.shell',
    'hosts.delete',
    'accounts.write',
  ],
  'user-admin': ['access.read', 'access.manage'],
};

export const ROLE_TONE: Record<Role, Tone> = { viewer: 'neutral', operator: 'info', admin: 'accent', 'user-admin': 'violet' };

/** "all namespaces", "lab", "lab, default". */
export function namespacesText(namespaces: readonly string[]): string {
  if (namespaces.length === 0 || namespaces.includes(ALL_NAMESPACES)) return 'all namespaces';
  return namespaces.join(', ');
}

/**
 * Where a role or permission applies, to follow its name: " in all
 * namespaces", " in lab". With one namespace in use (multi false), all
 * namespaces go without saying: "".
 */
export function inNamespaces(namespaces: readonly string[], multi = true): string {
  if (!multi && (namespaces.length === 0 || namespaces.includes(ALL_NAMESPACES))) return '';
  return ` in ${namespacesText(namespaces)}`;
}

/** "admin in all namespaces", "operator in lab"; "admin" with one namespace in use. */
export function grantText(g: Pick<RoleGrant, 'role' | 'namespaces'>, multi = true): string {
  return `${g.role}${inNamespaces(g.namespaces, multi)}`;
}

export const SUBJECT_HELP: Record<Subject['kind'], string> = {
  User: 'A user of meshi, by name',
  Group: "A group the provider lists at sign-in (not Google's)",
  Email: 'A verified email (not Microsoft Entra ID or GitHub)',
  Subject: "The provider's stable ID of a person",
};

/** A subject in a sentence: "user alice", "group platform-admins at corp". */
export function subjectText(s: Subject): string {
  if (s.kind === 'User') return `user ${s.name}`;
  return `${s.kind.toLowerCase()} ${s.name} at ${s.provider ?? '?'}`;
}

/** The label and look of a user's state. */
export const USER_STATE: Record<string, { label: string; tone: Tone; help: string }> = {
  Active: { label: 'Active', tone: 'success', help: 'Can sign in' },
  Locked: { label: 'Locked', tone: 'warning', help: 'Too many failed sign-ins; unlocks by itself after the lockout, or when unlocked' },
  Disabled: { label: 'Disabled', tone: 'danger', help: 'Cannot sign in; its sessions ended' },
  Inactive: { label: 'Inactive', tone: 'warning', help: 'No sign-in for too long; a user-admin must reactivate it' },
  PendingPasswordChange: { label: 'Password change pending', tone: 'info', help: 'Has a temporary password and chooses a new one at the next sign-in' },
  NoCredentials: { label: 'No password', tone: 'neutral', help: 'Made with kubectl, or its password went with a lost key of the database; cannot sign in until its password is reset' },
};

export function userState(u: User): { label: string; tone: Tone; help: string } {
  return USER_STATE[u.state] ?? { label: u.state || 'Unknown', tone: 'neutral', help: '' };
}

/** The label and meaning of a binding's source. */
export const BINDING_SOURCE: Record<string, { label: string; help: string }> = {
  api: { label: 'meshi', help: 'Made in the UI or through the API' },
  configuration: { label: 'configuration', help: 'Defined in the Helm values or auth.yaml; change it there' },
  kubernetes: { label: 'kubectl', help: 'Made or last changed with kubectl, outside meshi' },
};

export function bindingSource(b: RoleBinding): { label: string; help: string } {
  return BINDING_SOURCE[b.source] ?? { label: b.source || 'unknown', help: '' };
}

export const isConfigurationBinding = (b: RoleBinding) => b.source === 'configuration';

/** The presets of identity providers. */
export const PRESET_LABEL: Record<string, string> = {
  google: 'Google',
  github: 'GitHub',
  entra: 'Microsoft Entra ID',
  gitlab: 'GitLab',
  okta: 'Okta',
  keycloak: 'Keycloak',
  oidc: 'OpenID Connect',
};

export const presetLabel = (type: string) => PRESET_LABEL[type] ?? type;

/** How a person signed in: "Local", "Google", "API token". */
export function methodText(method: string, provider?: string, providers?: ProviderStatus[]): string {
  if (method === 'local') return 'Local';
  if (method === 'token') return 'API token';
  if (method === 'proxy') return 'Proxy';
  if (provider) return providers?.find((p) => p.id === provider)?.displayName ?? provider;
  return method || '—';
}

/** Who a session belongs to. */
export function sessionOwner(s: SessionInfo): string {
  return s.user ?? (s.method === 'token' ? 'API token' : '—');
}

const DAY = 24 * 3600_000;

/**
 * The client secret's expiry: a warning from 30 days before, an error
 * after; null when auth.yaml sets no date.
 */
export function secretExpiry(p: ProviderStatus, now: number): { tone: Tone; text: string } | null {
  if (!p.clientSecretExpires) return null;
  const at = Date.parse(p.clientSecretExpires);
  if (Number.isNaN(at)) return null;
  const days = Math.ceil((at - now) / DAY);
  if (days <= 0) return { tone: 'danger', text: p.clientSecretWarning || 'expired: sign-in fails until it is replaced' };
  if (days <= 30) return { tone: 'warning', text: p.clientSecretWarning || `expires in ${days} ${days === 1 ? 'day' : 'days'}` };
  return { tone: 'neutral', text: p.clientSecretWarning };
}

/** A DNS-1123 label of at most 63 characters: the name of a local user. */
export function userNameProblem(name: string): string | null {
  if (!name) return 'is required';
  if (name.length > 63) return 'at most 63 characters';
  if (!/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/.test(name)) return 'lower-case letters, digits and "-", starting and ending with a letter or digit';
  return null;
}

/** A Kubernetes object name (DNS-1123 subdomain): the name of a binding. */
export function bindingNameProblem(name: string): string | null {
  if (!name) return 'is required';
  if (name.length > 253) return 'at most 253 characters';
  if (!/^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/.test(name)) {
    return 'lower-case letters, digits, "-" and ".", starting and ending with a letter or digit';
  }
  return null;
}

/** A namespace name (DNS-1123 label). */
export function namespaceProblem(ns: string): string | null {
  if (ns.length > 63 || !/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/.test(ns)) return `"${ns}" is not a namespace name`;
  return null;
}

export const REASON_MIN = 3;
export const REASON_MAX = 500;

/** A reason for the audit log: 3 to 500 characters. */
export function reasonProblem(reason: string): string | null {
  const n = [...reason.trim()].length;
  if (n === 0) return 'is required';
  if (n < REASON_MIN) return `at least ${REASON_MIN} characters`;
  if (n > REASON_MAX) return `at most ${REASON_MAX} characters`;
  return null;
}

/** What the API's refusals of access changes mean, before its own reason. */
const REFUSAL: Record<string, string> = {
  escalation: 'Refused: this would give access you do not hold yourself.',
  self_grant: 'Refused: you cannot change a binding that names you.',
  last_user_admin: 'Refused: nobody would be left who can manage access.',
  unknown_user: 'Refused: there is no such user.',
  forbidden: 'Refused: you may not do this.',
};

/**
 * A refusal of the API as a sentence and the API's reason: "Refused: this
 * would give access you do not hold yourself." and "this would give
 * hosts.force in all namespaces, which you do not hold there".
 */
export function refusal(err: unknown): { title: string | null; reason: string } {
  if (err instanceof ApiError) {
    const title = REFUSAL[err.code] ?? (err.status === 409 ? 'Refused.' : null);
    return { title, reason: err.message };
  }
  return { title: null, reason: errorMessage(err) };
}

/** refusal() in one string, for ConfirmDialog's error: the sentence, then the API's reason on its own line. */
export function refusalText(err: unknown): string {
  const { title, reason } = refusal(err);
  return title ? `${title}\n${reason}` : reason;
}

/** A name for a new binding from its first subject and role: "otto-operator". */
export function suggestBindingName(subject: Subject | undefined, role: Role): string {
  const base = (subject?.name ?? '')
    .toLowerCase()
    .replace(/@.*$/, '')
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 40)
    .replace(/-+$/, '');
  return base ? `${base}-${role}` : '';
}
