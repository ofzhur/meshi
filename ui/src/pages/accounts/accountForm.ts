// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The add and edit account forms' state, checks and request bodies.

import type { KeyValueRow } from '../../components/KeyValueEditor';
import type { AccountCreate, Info, InspectionInput, ProviderType } from '../../api/types';
import type { NamespaceGrant } from '../../auth/auth-context';
import { validateLabelKey, validateLabelValue } from '../../lib/labels';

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

export interface InspectionForm {
  enabled: boolean;
  /** paste a key, name an existing Secret, or keep the account's key (edit). */
  keyMode: 'paste' | 'existing' | 'keep';
  sshPrivateKey: string;
  existingSecret: string;
  user: string;
  port: string;
  auto: boolean;
}

export const emptyInspection = (): InspectionForm => ({
  enabled: false,
  keyMode: 'paste',
  sshPrivateKey: '',
  existingSecret: '',
  user: 'root',
  port: '22',
  auto: false,
});

/** Problems of the inspection settings by API field name. */
export function checkInspection(f: InspectionForm): Record<string, string> {
  const e: Record<string, string> = {};
  if (!f.enabled) return e;
  if (f.keyMode === 'paste' && !f.sshPrivateKey.trim()) e['inspection.sshPrivateKey'] = 'paste a private key';
  if (f.keyMode === 'paste' && f.sshPrivateKey.trim() && !f.sshPrivateKey.includes('PRIVATE KEY')) {
    e['inspection.sshPrivateKey'] = 'is not a private key in OpenSSH or PEM form';
  }
  if (f.keyMode === 'existing') {
    const p = checkSecretName(f.existingSecret.trim());
    if (p) e['inspection.existingSecret'] = p;
  }
  if (/\s/.test(f.user)) e['inspection.user'] = 'is not a login name';
  const port = Number(f.port || '22');
  if (!Number.isInteger(port) || port < 1 || port > 65535) e['inspection.port'] = 'must be between 1 and 65535';
  return e;
}

export function inspectionInput(f: InspectionForm): InspectionInput {
  const out: InspectionInput = { user: f.user.trim() || 'root', port: Number(f.port || '22'), auto: f.auto };
  if (f.keyMode === 'paste') out.sshPrivateKey = f.sshPrivateKey.trim() + '\n';
  if (f.keyMode === 'existing') out.existingSecret = f.existingSecret.trim();
  return out;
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
}

export function newAddForm(type: ProviderType | undefined, namespace: string): AddForm {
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
  if (f.inspection.enabled) body.inspection = inspectionInput(f.inspection);
  return body;
}
