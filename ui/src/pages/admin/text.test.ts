// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { ProviderStatus } from '../../api/admin';
import { ApiError } from '../../api/client';
import {
  bindingNameProblem,
  grantText,
  inNamespaces,
  methodText,
  namespacesText,
  PERMISSION_HELP,
  reasonProblem,
  refusal,
  refusalText,
  ROLE_HELP,
  secretExpiry,
  subjectText,
  suggestBindingName,
  userNameProblem,
} from './text';

const DAY = 24 * 3600_000;

describe('administration texts', () => {
  it('names namespaces and grants', () => {
    expect(namespacesText(['*'])).toBe('all namespaces');
    expect(namespacesText(['lab', 'default'])).toBe('lab, default');
    expect(grantText({ role: 'operator', namespaces: ['lab'] })).toBe('operator in lab');
    expect(grantText({ role: 'admin', namespaces: ['*'] })).toBe('admin in all namespaces');
    expect(subjectText({ kind: 'User', name: 'alice' })).toBe('user alice');
    expect(subjectText({ kind: 'Group', provider: 'corp', name: 'platform-admins' })).toBe('group platform-admins at corp');
  });

  it('says that an operator may accept hosts, and with which permissions', () => {
    expect(ROLE_HELP.operator).toContain('accepting hosts');
    expect(PERMISSION_HELP['hosts.operate']).toContain('accept');
    expect(PERMISSION_HELP['hosts.update']).toContain('with hosts.operate, accept hosts that are not acquired');
  });

  it('says that an operator may restart a server into the rescue system', () => {
    expect(ROLE_HELP.operator).toContain('acquiring hosts through the rescue system (which restarts them)');
    expect(PERMISSION_HELP['hosts.operate']).toMatch(/acquire through the rescue system,? .*with hosts\.update/);
    expect(PERMISSION_HELP['hosts.update']).toMatch(/with hosts\.operate, .*acquire them through the rescue system/);
  });

  it('leaves all namespaces unsaid with one namespace in use, and names the others', () => {
    expect(inNamespaces(['*'])).toBe(' in all namespaces');
    expect(inNamespaces(['*'], false)).toBe('');
    expect(inNamespaces([], false)).toBe('');
    expect(inNamespaces(['lab'], false)).toBe(' in lab');
    expect(grantText({ role: 'admin', namespaces: ['*'] }, false)).toBe('admin');
    expect(grantText({ role: 'operator', namespaces: ['lab', 'default'] }, false)).toBe('operator in lab, default');
  });

  it('checks names and reasons as the API does', () => {
    expect(userNameProblem('alice')).toBeNull();
    expect(userNameProblem('')).toBe('is required');
    expect(userNameProblem('Alice')).toMatch(/lower-case/);
    expect(userNameProblem('a'.repeat(64))).toBe('at most 63 characters');
    expect(bindingNameProblem('team-a.operators')).toBeNull();
    expect(bindingNameProblem('-x')).toMatch(/lower-case/);
    expect(reasonProblem('  ')).toBe('is required');
    expect(reasonProblem('ok')).toBe('at least 3 characters');
    expect(reasonProblem('TICKET-1')).toBeNull();
    expect(reasonProblem('x'.repeat(501))).toBe('at most 500 characters');
  });

  it('puts a sentence before the reason of a refusal', () => {
    const escalation = new ApiError(403, 'escalation', 'this would give hosts.force in all namespaces, which you do not hold there');
    expect(refusal(escalation)).toEqual({
      title: 'Refused: this would give access you do not hold yourself.',
      reason: 'this would give hosts.force in all namespaces, which you do not hold there',
    });
    expect(refusalText(new ApiError(409, 'last_user_admin', 'give another user user-admin first'))).toBe(
      'Refused: nobody would be left who can manage access.\ngive another user user-admin first',
    );
    expect(refusal(new ApiError(409, 'conflict', 'binding x is part of the configuration (auth.yaml); change it there')).title).toBe('Refused.');
    expect(refusal(new ApiError(422, 'invalid', 'reason: 3 to 500 characters')).title).toBeNull();
  });

  it('warns of client secrets from 30 days before they expire', () => {
    const now = Date.parse('2026-12-12T10:00:00Z');
    const p = (offset: number | null): ProviderStatus => ({
      id: 'corp',
      displayName: 'Example Corp',
      type: 'entra',
      ready: true,
      reason: '',
      callbackURL: '',
      restrictions: [],
      clientSecretExpires: offset === null ? null : new Date(now + offset).toISOString(),
      clientSecretWarning: '',
      lastSignIn: null,
    });
    expect(secretExpiry(p(null), now)).toBeNull();
    expect(secretExpiry(p(90 * DAY), now)?.tone).toBe('neutral');
    expect(secretExpiry(p(30 * DAY), now)).toEqual({ tone: 'warning', text: 'expires in 30 days' });
    expect(secretExpiry(p(-DAY), now)?.tone).toBe('danger');
  });

  it('names sign-in methods and suggests binding names', () => {
    expect(methodText('local')).toBe('Local');
    expect(methodText('token')).toBe('API token');
    expect(methodText('oidc', 'google', [{ id: 'google', displayName: 'Google' } as ProviderStatus])).toBe('Google');
    expect(suggestBindingName({ kind: 'Email', provider: 'google', name: 'Jane.Doe@example.com' }, 'viewer')).toBe('jane-doe-viewer');
    expect(suggestBindingName(undefined, 'viewer')).toBe('');
  });
});
