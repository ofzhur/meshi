// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { ApiError } from '../api/client';
import { PERMISSIONS, type PermissionMap, type Session } from '../api/types';
import { info } from '../test/fixtures';
import {
  canIn,
  idleMinutes,
  idleSentence,
  isPermission,
  namespacesIn,
  permissionsFromInfo,
  readSignInError,
  sessionEndedNotice,
  withoutSignInError,
  writesAnywhere,
} from './auth-context';

// An operator of team-a, a viewer of team-b, and a user-admin.
const mixed: PermissionMap = {
  '*': ['access.read', 'access.manage'],
  'team-a': ['inventory.read', 'hosts.operate', 'hosts.update', 'accounts.sync', 'hosts.install'],
  'team-b': ['inventory.read'],
};

describe('canIn', () => {
  it('answers per namespace', () => {
    expect(canIn(mixed, 'hosts.operate', 'team-a')).toBe(true);
    expect(canIn(mixed, 'hosts.operate', 'team-b')).toBe(false);
    expect(canIn(mixed, 'inventory.read', 'team-b')).toBe(true);
    expect(canIn(mixed, 'inventory.read', 'team-c')).toBe(false);
    expect(canIn(mixed, 'hosts.delete', 'team-a')).toBe(false);
  });

  it('asks for all namespaces with "" and "*"', () => {
    for (const all of ['', '*']) {
      expect(canIn(mixed, 'inventory.read', all)).toBe(false);
      expect(canIn(mixed, 'access.manage', all)).toBe(true);
      expect(canIn({ '*': ['inventory.read'] }, 'inventory.read', all)).toBe(true);
    }
  });

  it('holds what "*" holds in every namespace', () => {
    for (const perm of PERMISSIONS) {
      expect(canIn({ '*': [...PERMISSIONS] }, perm, 'any')).toBe(true);
      expect(canIn({}, perm, 'any')).toBe(false);
    }
  });

  it('counts access permissions only where held for all namespaces', () => {
    expect(canIn({ 'team-a': ['access.read'] }, 'access.read', 'team-a')).toBe(false);
    expect(canIn({ '*': ['access.read'] }, 'access.read', 'team-a')).toBe(true);
  });
});

describe('namespacesIn', () => {
  it('lists the namespaces, sorted, or says all', () => {
    expect(namespacesIn(mixed, 'inventory.read')).toEqual({ all: false, names: ['team-a', 'team-b'] });
    expect(namespacesIn(mixed, 'hosts.operate')).toEqual({ all: false, names: ['team-a'] });
    expect(namespacesIn(mixed, 'access.manage')).toEqual({ all: true, names: [] });
    expect(namespacesIn(mixed, 'accounts.write')).toEqual({ all: false, names: [] });
    expect(namespacesIn({ 'team-a': ['access.read'] }, 'access.read')).toEqual({ all: false, names: [] });
  });
});

describe('writesAnywhere', () => {
  it('looks for inventory writes only', () => {
    expect(writesAnywhere(mixed)).toBe(true);
    expect(writesAnywhere({ '*': ['inventory.read', 'access.read', 'access.manage'] })).toBe(false);
    expect(writesAnywhere({ lab: ['accounts.write'] })).toBe(true);
    expect(writesAnywhere({})).toBe(false);
  });
});

describe('permissionsFromInfo', () => {
  it('follows the role for a server without GET /api/v1/session', () => {
    expect(canIn(permissionsFromInfo(info('admin')), 'accounts.write', 'lab')).toBe(true);
    expect(canIn(permissionsFromInfo(info('admin')), 'access.read', '')).toBe(false);
    expect(writesAnywhere(permissionsFromInfo(info('viewer')))).toBe(false);
    expect(canIn(permissionsFromInfo(info('viewer')), 'inventory.read', 'lab')).toBe(true);
    expect(writesAnywhere(permissionsFromInfo({ ...info('admin'), readOnly: true }))).toBe(false);
    expect(writesAnywhere(permissionsFromInfo({ ...info('viewer'), authMode: 'none' }))).toBe(true);
  });
});

describe('isPermission', () => {
  it('knows every permission', () => {
    expect(PERMISSIONS.every(isPermission)).toBe(true);
    expect(isPermission('authenticated')).toBe(false);
  });
});

function sessionWithIdle(minutes: number): Session {
  const last = Date.parse('2026-12-12T10:00:00Z');
  return {
    principal: { name: 'user:alice', kind: 'User', method: 'local', mfa: true },
    session: {
      name: 's-1',
      method: 'local',
      createdAt: '2026-12-12T09:00:00Z',
      lastActivityAt: new Date(last).toISOString(),
      idleExpiresAt: new Date(last + minutes * 60_000).toISOString(),
      expiresAt: '2026-12-12T17:00:00Z',
      address: '192.0.2.1',
      current: true,
    },
    permissions: {},
    roles: [],
  };
}

describe('sessionEndedNotice', () => {
  const ended = (reason: string, message = '') => new ApiError(401, 'session_ended', message, { reason });

  it('says why a session ended', () => {
    expect(sessionEndedNotice(ended('absolute'))).toMatch(/time limit/);
    expect(sessionEndedNotice(ended('user_disabled'))).toBe('Your account was disabled.');
    expect(sessionEndedNotice(ended('credentials_changed'))).toMatch(/password or two-factor/);
    expect(sessionEndedNotice(ended('token_rotated'))).toMatch(/token was replaced/);
    // Its age is seldom the cause: somebody replaced the keyring.
    expect(sessionEndedNotice(ended('key_retired'))).toBe('You were signed out: the key of your session was retired. Sign in again.');
    expect(sessionEndedNotice(ended('mfa_required'))).toBe('Signing in now needs a second factor. Sign in again to set it up.');
    expect(sessionEndedNotice(new ApiError(401, 'invalid_session', 'bad mac'))).toMatch(/not valid/);
    expect(sessionEndedNotice(new ApiError(401, 'page_value_required', 'x'))).toMatch(/^On an http address/);
  });

  it('gives the idle limit in minutes when the session told it, else the API sentence', () => {
    expect(idleMinutes(sessionWithIdle(15))).toBe(15);
    expect(idleMinutes(null)).toBeNull();
    expect(sessionEndedNotice(ended('idle', 'You were signed out after 15 minutes without activity.'), 10)).toBe(
      'You were signed out after 10 minutes without activity.',
    );
    expect(sessionEndedNotice(ended('idle', 'You were signed out after 15 minutes without activity.'))).toBe(
      'You were signed out after 15 minutes without activity.',
    );
    expect(sessionEndedNotice(ended('idle'))).toBe('You were signed out after a time without activity.');
    expect(idleSentence(1)).toBe('You were signed out after 1 minute without activity.');
  });

  it('says something general for anything else, never the code', () => {
    expect(sessionEndedNotice(ended('something_new', 'internal detail'))).toBe('Your session ended. Sign in again.');
    expect(sessionEndedNotice(new ApiError(401, 'unauthorized', 'no credentials'))).toBe('Your session ended. Sign in again.');
    expect(sessionEndedNotice(new Error('boom'))).toBe('Your session ended. Sign in again.');
  });
});

describe('readSignInError', () => {
  it('reads the code and a ref that is safe to show', () => {
    expect(readSignInError('?signin_error=no_access&ref=req-01JABC')).toEqual({ code: 'no_access', ref: 'req-01JABC' });
    expect(readSignInError('?signin_error=restricted')).toEqual({ code: 'restricted', ref: null });
    expect(readSignInError('')).toBeNull();
    expect(readSignInError('?namespace=lab')).toBeNull();
  });

  it('keeps no markup, spaces or long values', () => {
    expect(readSignInError('?signin_error=%3Cb%3Ehi%3C%2Fb%3E&ref=a%20b')).toEqual({ code: 'unknown', ref: null });
    expect(readSignInError(`?signin_error=x&ref=${'a'.repeat(41)}`)).toEqual({ code: 'x', ref: null });
    expect(readSignInError(`?signin_error=${'a'.repeat(65)}`)?.code).toBe('unknown');
  });

  it('takes the parameters out of the address and keeps the rest', () => {
    expect(withoutSignInError('?signin_error=no_access&ref=r1&namespace=lab')).toBe('?namespace=lab');
    expect(withoutSignInError('?signin_error=no_access')).toBe('');
  });
});
