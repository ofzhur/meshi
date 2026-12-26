// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { ApiError } from '../api/client';
import type { AuthMethods, PrincipalInfo, ProviderButton, SessionInfo } from '../api/types';
import { cleanCode, groupSecret, isTotpCode, recoveryCodesFile } from './codes';
import {
  AUTH_UNAVAILABLE,
  GENERIC_SIGN_IN_FAILURE,
  passwordRules,
  signInErrorText,
  signInFailure,
  STEP_EXPIRED,
  TOKEN_NOT_ACCEPTED,
  tryAgainIn,
  violationText,
} from './errors';
import { initials, isOwnSession, methodLabel, principalName, rolesSummary, tokenRole } from './principal';
import {
  forgetRememberedProvider,
  otherHostURL,
  PROVIDER_KEY,
  providersURL,
  providerHref,
  rememberedProvider,
  rememberProvider,
  returnPath,
} from './signin';

const google: ProviderButton = { id: 'google', displayName: 'Google', icon: 'google', available: true, loginURL: '/auth/login/google' };
const github: ProviderButton = { id: 'gh', displayName: 'GitHub', icon: 'github', available: true, loginURL: '/auth/login/gh' };

describe('signInErrorText', () => {
  const cases: [string, string][] = [
    ['restricted', 'Your account is not in an organization, domain or group allowed here.'],
    ['mfa_required', 'This installation requires multi-factor authentication. Sign in at your provider with MFA.'],
    ['user_disabled', 'Your account is disabled.'],
    ['user_inactive', 'Your account was deactivated after a long time without sign-in. Ask an administrator to reactivate it.'],
    ['provider_unavailable', 'Sign-in with Google failed. Try again, or ask an administrator.'],
    ['provider_error', 'Sign-in with Google failed. Try again, or ask an administrator.'],
    ['login_expired', 'The sign-in took too long or was started in another tab. Try again.'],
    ['state_mismatch', 'The sign-in took too long or was started in another tab. Try again.'],
    ['identity_conflict', 'Another meshi user already has the email address of this account. Ask an administrator.'],
    ['too_many_groups', 'Your account is in more groups than Google sends. Ask an administrator.'],
    ['auth_too_old', 'meshi needs a fresh sign-in at Google. Sign out there, then try again.'],
    ['email_unverified', 'Your email address is not verified at Google. Verify it there, then try again.'],
    ['invalid_token', 'meshi could not check the answer of Google. Try again, or ask an administrator.'],
    ['auth_unavailable', AUTH_UNAVAILABLE],
    ['too_many_failures', 'Too many sign-ins were started from your address. Wait a minute, then try again.'],
  ];
  it.each(cases)('says %s in words, with the reference below', (code, text) => {
    expect(signInErrorText({ code, ref: 'ref-1' }, google)).toEqual({ text, ref: 'ref-1' });
  });

  it('puts the reference of no_access into the sentence', () => {
    expect(signInErrorText({ code: 'no_access', ref: 'abc123' }, google)).toEqual({
      text: 'You signed in, but you have no role in meshi. Ask an administrator for access and give them this reference: abc123.',
      ref: null,
    });
    expect(signInErrorText({ code: 'no_access', ref: null }, null).text).toBe(
      'You signed in, but you have no role in meshi. Ask an administrator for access.',
    );
  });

  it('explains restricted for GitHub with the organization approval', () => {
    expect(signInErrorText({ code: 'restricted', ref: null }, github).text).toMatch(/has not approved meshi's OAuth app/);
  });

  it('names no provider it does not know', () => {
    expect(signInErrorText({ code: 'provider_error', ref: null }, null).text).toBe(
      'Sign-in with your identity provider failed. Try again, or ask an administrator.',
    );
  });

  it('never shows an unknown code', () => {
    const t = signInErrorText({ code: '<script>alert(1)</script>', ref: 'r' }, google);
    expect(t).toEqual({ text: GENERIC_SIGN_IN_FAILURE, ref: 'r' });
  });
});

describe('signInFailure', () => {
  it('takes the API sentence of invalid_credentials, which names no factor', () => {
    const msg = 'Sign-in failed. Check your user name, password and code. After 10 failed attempts an account is locked for 30 minutes.';
    expect(signInFailure(new ApiError(401, 'invalid_credentials', msg), 'password')).toBe(msg);
    expect(signInFailure(new ApiError(401, 'invalid_credentials', 'bad password for alice'), 'password')).toBe(
      'Sign-in failed. Check your user name and password.',
    );
    expect(signInFailure(new ApiError(401, 'invalid_credentials', 'wrong code'), 'code')).toBe(
      'Sign-in failed. Check your user name, password and code.',
    );
  });

  it('says how long to wait after too many attempts', () => {
    expect(signInFailure(new ApiError(429, 'too_many_requests', 'x', { retryAfter: 600 }), 'password')).toBe(
      'Too many failed sign-ins. Try again in 10 minutes.',
    );
    expect(signInFailure(new ApiError(429, 'too_many_requests', 'x'), 'code')).toBe('Too many failed sign-ins. Try again later.');
  });

  it('keeps today\'s sentence for a refused token', () => {
    expect(signInFailure(new ApiError(401, 'invalid_token', 'x'), 'token')).toBe(TOKEN_NOT_ACCEPTED);
  });

  it('asks to start again when the step expired', () => {
    expect(signInFailure(new ApiError(401, 'invalid_session', 'x'), 'code')).toBe(STEP_EXPIRED);
  });

  it('says when sign-in cannot be checked', () => {
    expect(signInFailure(new ApiError(503, 'auth_unavailable', 'x', { retryAfter: 30 }), 'password')).toBe(AUTH_UNAVAILABLE);
  });

  it.each(['password', 'code', 'token'] as const)("shows the API's sentence when the database failed (%s)", (step) => {
    const msg = "meshi's database does not answer, or cannot store anything, at the moment; meshi's log says why. Try again later (reference abc123)";
    expect(signInFailure(new ApiError(503, 'unavailable', msg), step)).toBe(msg);
  });

  it('says that meshi is busy for any other 503', () => {
    expect(signInFailure(new ApiError(503, 'busy', 'x'), 'password')).toBe('meshi is busy. Try again in 2 seconds.');
    expect(signInFailure(new ApiError(503, 'busy', 'x', { retryAfter: 5 }), 'code')).toBe('meshi is busy. Try again in 5 seconds.');
  });

  it('counts seconds and minutes', () => {
    expect(tryAgainIn(1)).toBe('in 1 second');
    expect(tryAgainIn(45)).toBe('in 45 seconds');
    expect(tryAgainIn(61)).toBe('in 2 minutes');
    expect(tryAgainIn(null)).toBe('later');
  });
});

describe('password rules', () => {
  it('lists the policy', () => {
    expect(passwordRules({ minLength: 15, maxLength: 128, composition: 'letters-and-digits' })).toEqual([
      '15 to 128 characters',
      'At least one letter and one digit',
      'Not a common password, and not your user name, your name or "meshi"',
    ]);
    expect(passwordRules({ minLength: 12, maxLength: 64, composition: 'none' })).toHaveLength(2);
  });

  it('writes a broken rule as a list item', () => {
    expect(violationText({ rule: 'too_short', message: 'shorter than 15 characters' })).toBe('Shorter than 15 characters');
    expect(violationText({ rule: 'common', message: '' })).toBe('common');
  });
});

describe('principal', () => {
  const alice: PrincipalInfo = {
    name: 'user:alice',
    kind: 'User',
    user: 'alice',
    displayName: 'Alice Example',
    method: 'local',
    mfa: true,
    authTime: null,
  };
  const token: PrincipalInfo = { name: 'token:viewer', kind: 'Token', method: 'token', mfa: false, authTime: null };

  it('names people and tokens', () => {
    expect(principalName(alice)).toBe('Alice Example');
    expect(principalName({ ...alice, displayName: ' ' })).toBe('alice');
    expect(principalName(token)).toBe('viewer');
    expect(initials('Alice Example')).toBe('AE');
    expect(initials('bob')).toBe('B');
    expect(initials('jane.doe@example.com')).toBe('JD');
    expect(initials('')).toBe('?');
    expect(tokenRole(token)).toBe('viewer');
    expect(tokenRole(alice)).toBeNull();
  });

  it('says how someone signed in', () => {
    expect(methodLabel(alice, [])).toBe('Local user');
    expect(methodLabel({ method: 'oidc', provider: 'google' }, [google])).toBe('Signed in with Google');
    expect(methodLabel({ method: 'oidc', provider: 'gone' }, [google])).toBe('Signed in with gone');
    expect(methodLabel({ method: 'github', provider: undefined }, [])).toBe('Signed in with GitHub');
    expect(methodLabel({ method: 'token' }, [], 'admin')).toBe('API token (admin)');
    expect(methodLabel({ method: 'proxy' }, [])).toBe('Signed in through a proxy');
  });

  it('sums up roles per namespace, highest first', () => {
    expect(
      rolesSummary([
        { role: 'viewer', namespaces: ['default'] },
        { role: 'operator', namespaces: ['test', 'lab'] },
        { role: 'admin', namespaces: ['*'] },
      ]),
    ).toBe('admin in all namespaces; operator in lab, test; viewer in default');
    expect(rolesSummary([])).toBe('No role');
    // With one namespace in use, all namespaces go without saying.
    expect(
      rolesSummary(
        [
          { role: 'user-admin', namespaces: ['*'] },
          { role: 'viewer', namespaces: ['lab'] },
        ],
        false,
      ),
    ).toBe('user-admin; viewer in lab');
  });

  it("keeps a person's own sessions out of everyone's", () => {
    const s = (user: string | undefined, current = false): SessionInfo => ({
      name: `s-${user ?? 'token'}`,
      user,
      method: user ? 'local' : 'token',
      createdAt: '2026-12-12T10:00:00Z',
      lastActivityAt: '2026-12-12T10:00:00Z',
      idleExpiresAt: '2026-12-12T10:15:00Z',
      expiresAt: '2026-12-12T18:00:00Z',
      address: '192.0.2.1',
      current,
    });
    expect(isOwnSession(s('alice'), alice)).toBe(true);
    expect(isOwnSession(s('bob'), alice)).toBe(false);
    expect(isOwnSession(s(undefined), alice)).toBe(false);
    // A token's own session is the current one only.
    expect(isOwnSession(s(undefined, true), token)).toBe(true);
    expect(isOwnSession(s(undefined), token)).toBe(false);
    expect(isOwnSession(s('alice'), token)).toBe(false);
    expect(isOwnSession(s('alice'), undefined)).toBe(false);
  });
});

describe('sign-in helpers', () => {
  it('returns to this page without signin_error', () => {
    expect(returnPath({ pathname: '/hosts/default/a', search: '?signin_error=no_access&ref=x&q=1' })).toBe('/hosts/default/a?q=1');
    expect(returnPath({ pathname: '//evil.example.com', search: '' })).toBe('/');
    expect(returnPath({ pathname: `/${'a'.repeat(600)}`, search: '' })).toBe('/');
  });

  it('links a provider only on meshi', () => {
    expect(providerHref('/auth/login/google', '/hosts?ns=lab')).toBe('/auth/login/google?return=%2Fhosts%3Fns%3Dlab');
    expect(providerHref('/auth/login/x?a=1', '/')).toBe('/auth/login/x?a=1&return=%2F');
    expect(providerHref('https://idp.example.com/authorize', '/')).toBeNull();
    expect(providerHref('//idp.example.com/authorize', '/')).toBeNull();
    expect(providerHref('javascript:alert(1)', '/')).toBeNull();
  });

  it('remembers the provider of this tab until the page names it', () => {
    rememberProvider('google');
    expect(window.sessionStorage.getItem(PROVIDER_KEY)).toBe('google');
    expect(rememberedProvider([google])).toEqual(google);
    expect(rememberedProvider([github])).toBeNull();
    forgetRememberedProvider();
    expect(rememberedProvider([google])).toBeNull();
  });

  it('links to publicURL only when this page cannot sign in with an account', () => {
    const methods: AuthMethods = { sessions: false, publicURL: 'https://meshi.example.com', tokens: true, identityProviders: [] };
    expect(otherHostURL(methods)?.href).toBe('https://meshi.example.com/');
    expect(otherHostURL({ ...methods, sessions: true })).toBeNull();
    expect(otherHostURL({ ...methods, publicURL: 'javascript:alert(1)' })).toBeNull();
    expect(otherHostURL({ ...methods, publicURL: undefined })).toBeNull();
    expect(otherHostURL(null)).toBeNull();
  });

  it('links to publicURL for the providers only when they do not start here', () => {
    const methods: AuthMethods = { sessions: true, tokens: true, identityProviders: [google], identityProvidersAt: 'http://127.0.0.1:8080' };
    expect(providersURL(methods)?.href).toBe('http://127.0.0.1:8080/');
    expect(providersURL({ ...methods, identityProvidersAt: undefined })).toBeNull();
    expect(providersURL({ ...methods, identityProvidersAt: 'javascript:alert(1)' })).toBeNull();
    expect(providersURL({ ...methods, identityProviders: [] })).toBeNull();
    expect(providersURL(null)).toBeNull();
  });
});

describe('codes', () => {
  it('reads what people type', () => {
    expect(cleanCode(' 123 456 ')).toBe('123456');
    expect(cleanCode('123-456')).toBe('123456');
    expect(isTotpCode('123456')).toBe(true);
    expect(isTotpCode('12345')).toBe(false);
    expect(isTotpCode('12345a')).toBe(false);
  });

  it('groups the secret by four', () => {
    expect(groupSecret('JBSWY3DPEHPK3PXP')).toBe('JBSW Y3DP EHPK 3PXP');
    expect(groupSecret('JBSWY3')).toBe('JBSW Y3');
  });

  it('writes the recovery codes file', () => {
    expect(recoveryCodesFile(['a', 'b'], 'alice', 'meshi.example.com')).toBe(
      'meshi recovery codes for alice (meshi.example.com)\n' +
        'Each code signs you in once, in place of a code from your authenticator app.\n\na\nb\n',
    );
  });
});
