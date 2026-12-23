// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The add and edit account forms' state, checks and request bodies.

import type { KeyValueRow } from '../../components/KeyValueEditor';
import type { AccountCreate, AccountInspection, AccountPatch, Info, InspectionInput, ProviderType } from '../../api/types';
import type { NamespaceGrant } from '../../auth/auth-context';
import { validateLabelKey, validateLabelValue } from '../../lib/labels';
import { rescueKeyUnreported } from '../../lib/rescue';

/** The longest account name: host names append the server ID. */
export const MAX_ACCOUNT_NAME = 40;

const DNS_SUBDOMAIN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/;
const GO_DURATION = /^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$/;

export function checkName(name: string): string | null {
  if (!name) return 'is required';
  if (name.length > MAX_ACCOUNT_NAME) return `must be at most ${MAX_ACCOUNT_NAME} characters`;
  if (!DNS_SUBDOMAIN.test(name)) return 'use lower-case letters, digits, "-" and "."; start and end with a letter or digit';
  return null;
}

export function checkSecretName(name: string): string | null {
  if (!name) return 'is required';
  if (name.length > 253 || !DNS_SUBDOMAIN.test(name)) return 'is not a Secret name';
  return null;
}

/** Checks a Go duration of at least a minute; "" is fine (the default applies). */
export function checkInterval(v: string): string | null {
  if (!v) return null;
  if (!GO_DURATION.test(v)) return 'is not a duration (e.g. 15m, 1h)';
  if (durationSeconds(v) < 60) return 'must be at least 1m';
  return null;
}

const UNIT_SECONDS: Record<string, number> = { ns: 1e-9, us: 1e-6, µs: 1e-6, ms: 1e-3, s: 1, m: 60, h: 3600 };

export function durationSeconds(v: string): number {
  let total = 0;
  for (const m of v.matchAll(/(\d+(?:\.\d+)?)(ns|us|µs|ms|s|m|h)/g)) {
    total += Number(m[1]) * (UNIT_SECONDS[m[2] ?? 's'] ?? 0);
  }
  return total;
}

export function rowsFromMap(m: Record<string, string>): KeyValueRow[] {
  return Object.entries(m)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, value]) => ({ key, value }));
}

/** The label map of the rows (empty keys skipped) and the problems by row. */
export function labelsFromRows(rows: KeyValueRow[]): { labels: Record<string, string>; errors: (string | null)[] } {
  const labels: Record<string, string> = {};
  const errors = rows.map((r) => {
    const key = r.key.trim();
    const value = r.value.trim();
    if (!key && !value) return null;
    const problem = validateLabelKey(key) ?? validateLabelValue(value) ?? (key in labels ? `${key} appears twice` : null);
    if (!problem) labels[key] = value;
    return problem;
  });
  return { labels, errors };
}

/** The longest password the API takes, in bytes (UTF-8). */
export const MAX_PASSWORD_BYTES = 1024;

export interface InspectionForm {
  enabled: boolean;
  /**
   * let meshi make a key (new settings), paste a key, name an existing
   * Secret, keep the account's key (edit), or none (password only).
   */
  keyMode: 'generate' | 'paste' | 'existing' | 'keep' | 'none';
  sshPrivateKey: string;
  existingSecret: string;
  /**
   * set a password (none while the field is empty, when the account has
   * none), keep the account's (edit), or remove it (edit).
   */
  passwordMode: 'set' | 'keep' | 'remove';
  /** Write-only: never filled from the account. */
  password: string;
  passwordToNewHostKey: boolean;
  /** The account has inspection settings (edit): a key left out of the request is kept. */
  saved: boolean;
  /** The account has a key, a password (edit): what "none" and "remove" take away. */
  keySaved: boolean;
  passwordSaved: boolean;
  user: string;
  port: string;
  auto: boolean;
  /** Keep the key at the ISP; it counts only with a key. */
  registerKey: boolean;
}

/** New settings: on, with a key meshi makes and keeps at the ISP, not automatic. */
export const emptyInspection = (): InspectionForm => ({
  enabled: true,
  keyMode: 'generate',
  sshPrivateKey: '',
  existingSecret: '',
  passwordMode: 'set',
  password: '',
  passwordToNewHostKey: false,
  saved: false,
  keySaved: false,
  passwordSaved: false,
  user: 'root',
  port: '22',
  auto: false,
  registerKey: true,
});

/** The form of an account's saved inspection settings (edit): the key and password kept, never shown. */
export function inspectionFormOf(saved: AccountInspection | null): InspectionForm {
  if (!saved) return emptyInspection();
  return {
    ...emptyInspection(),
    keyMode: saved.sshKeySecret ? 'keep' : 'none',
    saved: true,
    keySaved: Boolean(saved.sshKeySecret),
    passwordMode: saved.passwordSet ? 'keep' : 'set',
    passwordSaved: saved.passwordSet,
    passwordToNewHostKey: saved.passwordToNewHostKey,
    user: saved.user,
    port: String(saved.port),
    auto: saved.auto,
    // A key that this form gives the account is its first: as with new settings.
    registerKey: saved.sshKeySecret ? saved.registerKey : true,
  };
}

/** Whether the settings end with a key: one meshi makes counts. */
export function hasKey(f: InspectionForm): boolean {
  return f.keyMode !== 'none';
}

/** Whether the settings end with a password: a new one, or the account's kept. */
export function hasPassword(f: InspectionForm): boolean {
  return f.passwordMode === 'keep' || (f.passwordMode === 'set' && f.password !== '');
}

/**
 * Whether the settings may trust a new host key: with a password, which
 * then goes to it, and on an account whose provider reports no host key
 * for its rescue system, where meshi's key gets in.
 */
export function mayTrustNewHostKey(f: InspectionForm, provider: string): boolean {
  return hasPassword(f) || (hasKey(f) && rescueKeyUnreported(provider));
}

/** Problems of a password, as the API words them; never the password. */
export function checkPassword(password: string): string | null {
  const bytes = new TextEncoder().encode(password).length;
  if (bytes > MAX_PASSWORD_BYTES) return `must be at most ${MAX_PASSWORD_BYTES} bytes, not ${bytes}`;
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f-\u009f]/.test(password)) return 'must not hold control characters (line breaks, tabs)';
  return null;
}

/** Problems of a pasted private key; only the API can read it. */
export function checkPrivateKey(key: string): string | null {
  if (!key.trim()) return 'paste a private key';
  return key.includes('PRIVATE KEY') ? null : 'is not a private key in OpenSSH or PEM form';
}

/** Problems of the inspection settings by API field name. */
export function checkInspection(f: InspectionForm): Record<string, string> {
  const e: Record<string, string> = {};
  if (!f.enabled) return e;
  if (f.keyMode === 'paste') {
    const p = checkPrivateKey(f.sshPrivateKey);
    if (p) e['inspection.sshPrivateKey'] = p;
  }
  if (f.keyMode === 'existing') {
    const p = checkSecretName(f.existingSecret.trim());
    if (p) e['inspection.existingSecret'] = p;
  }
  if (f.passwordMode === 'set') {
    const p = f.password === '' ? (f.passwordSaved ? 'enter the new password' : null) : checkPassword(f.password);
    if (p) e['inspection.password'] = p;
  }
  if (!hasKey(f) && !hasPassword(f) && !e['inspection.password']) {
    e.inspection = 'give a key, a password or both: meshi logs in with one of them';
  }
  if (/\s/.test(f.user)) e['inspection.user'] = 'is not a login name';
  const port = Number(f.port || '22');
  if (!Number.isInteger(port) || port < 1 || port > 65535) e['inspection.port'] = 'must be between 1 and 65535';
  return e;
}

/**
 * The request of checked settings. A key or password kept is left out,
 * one taken away is null (the API keeps what a patch leaves out). New
 * settings leave the key out for a key meshi makes and send null for
 * none. registerKey goes with a key only, as the form shows it. provider
 * is the account's type.
 */
export function inspectionInput(f: InspectionForm, provider: string): InspectionInput {
  const out: InspectionInput = { user: f.user.trim() || 'root', port: Number(f.port || '22'), auto: f.auto };
  if (f.keyMode === 'paste') out.sshPrivateKey = f.sshPrivateKey.trim() + '\n';
  if (f.keyMode === 'existing') out.existingSecret = f.existingSecret.trim();
  if (f.keyMode === 'none' && (f.keySaved || !f.saved)) out.sshPrivateKey = null;
  // The password as typed: spaces at its ends are part of it.
  if (f.passwordMode === 'set' && f.password !== '') out.password = f.password;
  if (f.passwordMode === 'remove') out.password = null;
  if (mayTrustNewHostKey(f, provider) && f.passwordToNewHostKey) out.passwordToNewHostKey = true;
  if (hasKey(f)) out.registerKey = f.registerKey;
  return out;
}

/**
 * The request that has meshi keep the account's key at the ISP. The four
 * other settings go along as they are: a patch that leaves them out puts
 * them back to their defaults.
 */
export function registerKeyPatch({ user, port, auto, passwordToNewHostKey }: AccountInspection): AccountPatch {
  return { inspection: { user, port, auto, passwordToNewHostKey, registerKey: true } };
}

export interface AddForm {
  type: string;
  name: string;
  namespace: string;
  description: string;
  credMode: 'enter' | 'existing';
  credentials: Record<string, string>;
  existingSecret: string;
  syncInterval: string;
  paused: boolean;
  hostLabels: KeyValueRow[];
  inspection: InspectionForm;
  /** Examine the account's hosts before they are Available. */
  acquisition: boolean;
}

/** An empty form; acquisition is how it starts (info's acquisitionDefault). */
export function newAddForm(type: ProviderType | undefined, namespace: string, acquisition = false): AddForm {
  return {
    type: type?.name ?? '',
    name: '',
    namespace,
    description: '',
    credMode: 'enter',
    credentials: defaultCredentials(type),
    existingSecret: '',
    syncInterval: '',
    paused: false,
    hostLabels: [],
    inspection: emptyInspection(),
    acquisition,
  };
}

export function defaultCredentials(type: ProviderType | undefined): Record<string, string> {
  return Object.fromEntries((type?.fields ?? []).map((f) => [f.key, f.default]));
}

/**
 * The namespaces to offer for a new account: those where accounts.write
 * is held, or every namespace meshi knows when it is held in all.
 */
export function writableNamespaces(grant: NamespaceGrant, info: Pick<Info, 'defaultNamespace' | 'namespaces'>): string[] {
  if (!grant.all) return grant.names;
  return [...new Set([info.defaultNamespace, ...info.namespaces])].sort();
}

/** The namespace a new account starts in: the one shown, else the default, else the first one allowed. */
export function startNamespace(shown: string, grant: NamespaceGrant, info: Pick<Info, 'defaultNamespace'>): string {
  const ok = (ns: string) => grant.all || grant.names.includes(ns);
  if (shown && ok(shown)) return shown;
  if (ok(info.defaultNamespace)) return info.defaultNamespace;
  return grant.names[0] ?? shown;
}

/** Checks the form; problems by API field name ("name", "credentials.token"). */
export function checkAddForm(f: AddForm, type: ProviderType | undefined): Record<string, string> {
  const e: Record<string, string> = {};
  const name = checkName(f.name.trim());
  if (name) e.name = name;
  if (!f.namespace.trim()) e.namespace = 'is required';
  if (f.credMode === 'enter') {
    for (const field of type?.fields ?? []) {
      if (field.required && !(f.credentials[field.key] ?? '').trim()) e[`credentials.${field.key}`] = 'is required';
    }
  } else {
    const p = checkSecretName(f.existingSecret.trim());
    if (p) e.existingSecret = p;
  }
  const interval = checkInterval(f.syncInterval.trim());
  if (interval) e.syncInterval = interval;
  const { errors } = labelsFromRows(f.hostLabels);
  const labelProblem = errors.find(Boolean);
  if (labelProblem) e.hostLabels = labelProblem;
  return { ...e, ...checkInspection(f.inspection) };
}

/** The create request of a checked form. */
export function addFormBody(f: AddForm, type: ProviderType | undefined): AccountCreate {
  const body: AccountCreate = { namespace: f.namespace.trim(), name: f.name.trim(), type: f.type };
  if (f.description.trim()) body.description = f.description.trim();
  if (f.syncInterval.trim()) body.syncInterval = f.syncInterval.trim();
  if (f.paused) body.paused = true;
  const { labels } = labelsFromRows(f.hostLabels);
  if (Object.keys(labels).length) body.hostLabels = labels;
  if (f.credMode === 'enter') {
    const creds: Record<string, string> = {};
    for (const field of type?.fields ?? []) {
      const v = (f.credentials[field.key] ?? '').trim();
      if (v) creds[field.key] = v;
    }
    body.credentials = creds;
  } else {
    body.existingSecret = f.existingSecret.trim();
  }
  if (f.inspection.enabled) body.inspection = inspectionInput(f.inspection, f.type);
  // Always as the form shows it: the server's default may change meanwhile.
  body.acquisition = { enabled: f.acquisition };
  return body;
}
