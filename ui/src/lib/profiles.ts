// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { parseFieldErrors, type ApiError } from '../api/client';

/** ump's description of every field of a profile. */
export const PROFILE_DOCS = 'https://ump.zhurko.de/docs/profiles/';

/** ump's guide to a Talos that is installed: the first steps with talosctl. */
export const TALOS_DOCS = 'https://ump.zhurko.de/docs/talos/';

/**
 * A published profile's YAML to start one of your own from: without its
 * top-level name, which is the published one's. Everything else stays,
 * its comments included.
 */
export function withoutName(yaml: string): string {
  return yaml.replace(/^name:.*(?:\r?\n|$)/m, '');
}

const DNS_SUBDOMAIN = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$/;

/** Checks the name of a profile of your own; the API knows the names ump keeps for its own files too. */
export function checkProfileName(name: string): string | null {
  if (!name) return 'is required';
  if (name.length > 253) return 'must be at most 253 characters';
  if (!DNS_SUBDOMAIN.test(name)) return 'use lower-case letters, digits, "-" and "."; start and end with a letter or digit';
  return null;
}

/**
 * The problems of a refused profile by field (namespace, name, yaml).
 * The problem of the YAML comes last and is ump's message whole: it may
 * hold "; " and "name: " itself.
 */
export function profileProblems(err: ApiError): Record<string, string> {
  const m = /(^|; )yaml: /.exec(err.message);
  if (!m) return err.fieldErrors;
  return { ...parseFieldErrors(err.message.slice(0, m.index)), yaml: err.message.slice(m.index + m[0].length) };
}

/** The architectures as the lists show them; [] is not known. */
export function archsText(archs: readonly string[]): string {
  return archs.length > 0 ? archs.join(', ') : 'unknown';
}
