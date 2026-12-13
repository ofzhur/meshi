// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

/** The prefix of meshi's own labels and annotations (api/v1alpha1.Domain). */
export const DOMAIN = 'meshi.zhurko.de';

export const LABEL_ACCOUNT = `${DOMAIN}/account`;
export const LABEL_PROVIDER = `${DOMAIN}/provider`;

/**
 * Says whether a label key is meshi's own (api/v1alpha1.IsSystemLabel):
 * the sync worker sets and keeps those; operators cannot change them.
 */
export function isSystemLabel(key: string): boolean {
  const prefix = key.split('/', 2)[0] ?? '';
  return key === DOMAIN || key.startsWith(`${DOMAIN}/`) || prefix.endsWith(`.${DOMAIN}`);
}

const NAME_RE = /^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)$/;
const DNS_SUBDOMAIN_RE = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/;

/** Checks a label key as Kubernetes does; returns the problem or null. */
export function validateLabelKey(key: string): string | null {
  if (!key) return 'key is required';
  const parts = key.split('/');
  if (parts.length > 2) return 'a key has at most one "/"';
  const [prefix, name] = parts.length === 2 ? [parts[0] ?? '', parts[1] ?? ''] : ['', parts[0] ?? ''];
  if (parts.length === 2) {
    if (!prefix) return 'the prefix before "/" is empty';
    if (prefix.length > 253 || !DNS_SUBDOMAIN_RE.test(prefix)) return 'the prefix must be a DNS subdomain (example.com)';
  }
  if (!name) return 'the name is empty';
  if (name.length > 63) return 'the name is longer than 63 characters';
  if (!NAME_RE.test(name)) return 'use letters, digits, "-", "_" and "."; start and end with a letter or digit';
  if (isSystemLabel(key)) return `keys under ${DOMAIN}/ are meshi's own`;
  return null;
}

/** Checks a label value as Kubernetes does; returns the problem or null. */
export function validateLabelValue(value: string): string | null {
  if (value === '') return null;
  if (value.length > 63) return 'the value is longer than 63 characters';
  if (!NAME_RE.test(value)) return 'use letters, digits, "-", "_" and "."; start and end with a letter or digit';
  return null;
}

/**
 * The merge patch that turns the user labels `before` into `after`: a
 * changed or new key with its value, a removed key with null. System
 * labels are never in it.
 */
export function labelPatch(before: Record<string, string>, after: Record<string, string>): Record<string, string | null> {
  const patch: Record<string, string | null> = {};
  for (const [k, v] of Object.entries(after)) {
    if (isSystemLabel(k)) continue;
    if (before[k] !== v) patch[k] = v;
  }
  for (const k of Object.keys(before)) {
    if (isSystemLabel(k)) continue;
    if (!(k in after)) patch[k] = null;
  }
  return patch;
}

/** Splits labels into meshi's own and the operators', each sorted by key. */
export function splitLabels(labels: Record<string, string>): {
  system: [string, string][];
  user: [string, string][];
} {
  const entries = Object.entries(labels).sort(([a], [b]) => a.localeCompare(b));
  return {
    system: entries.filter(([k]) => isSystemLabel(k)),
    user: entries.filter(([k]) => !isSystemLabel(k)),
  };
}

/** The operators' labels only. */
export function userLabels(labels: Record<string, string>): Record<string, string> {
  return Object.fromEntries(Object.entries(labels).filter(([k]) => !isSystemLabel(k)));
}

/** A short form of a system label key for display: "meshi.zhurko.de/account" -> "account". */
export function shortSystemKey(key: string): string {
  return key.startsWith(`${DOMAIN}/`) ? key.slice(DOMAIN.length + 1) : key;
}
