// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What the sign-in page says when something fails: the signin_error of a
// provider sign-in, a refused password, code or token, and the password
// rules.

import { ApiError, errorMessage } from '../api/client';
import type { LocalMethod, PolicyViolation, ProviderButton } from '../api/types';
import type { SignInError } from './auth-context';

/** The provider a failed sign-in was with, when this tab knows it. */
export type SignInProvider = Pick<ProviderButton, 'displayName' | 'icon'>;

/** A signin_error as the page shows it. */
export interface SignInErrorText {
  text: string;
  /** The reference to show below the text; null when the text holds it or there is none. */
  ref: string | null;
}

export const GENERIC_SIGN_IN_FAILURE = 'Sign-in failed. Try again, or ask an administrator.';
export const AUTH_UNAVAILABLE = 'Sign-in is not available right now. Try again in a minute.';
export const STEP_EXPIRED = 'The sign-in took too long, was started in another tab, or the account was changed meanwhile. Sign in again.';
export const TOKEN_NOT_ACCEPTED = 'The API did not accept this token. Check that it is the admin or viewer token of this meshi.';
const INACTIVE = 'Your account was deactivated after a long time without sign-in. Ask an administrator to reactivate it.';

/**
 * The sentence for a provider sign-in that came back with signin_error
 * (design 11.2). The code itself is never shown: an unknown one gets the
 * general sentence. provider is the button this tab used, if known.
 */
export function signInErrorText(e: SignInError, provider: SignInProvider | null): SignInErrorText {
  const name = provider?.displayName ?? 'your identity provider';
  const withRef = (text: string): SignInErrorText => ({ text, ref: e.ref });
  switch (e.code) {
    case 'no_access':
      return e.ref
        ? {
            text: `You signed in, but you have no role in meshi. Ask an administrator for access and give them this reference: ${e.ref}.`,
            ref: null,
          }
        : { text: 'You signed in, but you have no role in meshi. Ask an administrator for access.', ref: null };
    case 'restricted':
      return withRef(
        provider?.icon === 'github'
          ? "Your account is not in an organization or team allowed here, or the organization has not approved meshi's OAuth app or needs you to authorize it for single sign-on."
          : 'Your account is not in an organization, domain or group allowed here.',
      );
    case 'mfa_required':
      return withRef('This installation requires multi-factor authentication. Sign in at your provider with MFA.');
    case 'user_disabled':
      return withRef('Your account is disabled.');
    case 'user_inactive':
      return withRef(INACTIVE);
    case 'provider_unavailable':
    case 'provider_error':
      return withRef(`Sign-in with ${name} failed. Try again, or ask an administrator.`);
    case 'login_expired':
    case 'state_mismatch':
      return withRef('The sign-in took too long or was started in another tab. Try again.');
    case 'identity_conflict':
      return withRef('Another meshi user already has the email address of this account. Ask an administrator.');
    case 'too_many_groups':
      return withRef(`Your account is in more groups than ${name} sends. Ask an administrator.`);
    case 'auth_too_old':
      return withRef(`meshi needs a fresh sign-in at ${name}. Sign out there, then try again.`);
    case 'email_unverified':
      return withRef(`Your email address is not verified at ${name}. Verify it there, then try again.`);
    case 'invalid_token':
      return withRef(`meshi could not check the answer of ${name}. Try again, or ask an administrator.`);
    case 'auth_unavailable':
      return withRef(AUTH_UNAVAILABLE);
    case 'too_many_failures':
      return withRef('Too many sign-ins were started from your address. Wait a minute, then try again.');
    default:
      return withRef(GENERIC_SIGN_IN_FAILURE);
  }
}

/** "in 45 seconds", "in 12 minutes"; "later" without a time. */
export function tryAgainIn(seconds: number | null): string {
  if (seconds === null || !Number.isFinite(seconds) || seconds <= 0) return 'later';
  if (seconds < 60) return `in ${Math.ceil(seconds)} ${Math.ceil(seconds) === 1 ? 'second' : 'seconds'}`;
  const m = Math.ceil(seconds / 60);
  return `in ${m} ${m === 1 ? 'minute' : 'minutes'}`;
}

/**
 * The sentence for a refused sign-in step: the user name and password
 * ("password"), a code ("code"), or a shared token ("token"). The
 * answer never says which factor was wrong.
 */
export function signInFailure(err: unknown, step: 'password' | 'code' | 'token'): string {
  if (!(err instanceof ApiError)) return errorMessage(err);
  if (err.status === 401) {
    if (step === 'token') return TOKEN_NOT_ACCEPTED;
    if (err.code === 'invalid_credentials') {
      // The API's sentence carries the lockout settings; it starts the same.
      if (err.message.startsWith('Sign-in failed.')) return err.message;
      return step === 'password'
        ? 'Sign-in failed. Check your user name and password.'
        : 'Sign-in failed. Check your user name, password and code.';
    }
    if (err.code === 'user_disabled') return 'Your account is disabled.';
    if (err.code === 'user_inactive') return INACTIVE;
    return STEP_EXPIRED;
  }
  if (err.status === 429) return `Too many failed sign-ins. Try again ${tryAgainIn(err.retryAfter)}.`;
  if (err.code === 'auth_unavailable') return AUTH_UNAVAILABLE;
  // meshi's own database failed: the API's sentence points to the log.
  if (err.code === 'unavailable') return errorMessage(err);
  if (err.status === 503) return `meshi is busy. Try again ${tryAgainIn(err.retryAfter ?? 2)}.`;
  return errorMessage(err);
}

/**
 * The sentence for a code that did not confirm a new app, or null when err is
 * something else. When the code belongs to another time, the API says how far
 * the phone and meshi are apart, and what time meshi has.
 */
export function newAppCodeProblem(err: unknown): string | null {
  if (!(err instanceof ApiError) || err.status !== 401 || err.code !== 'invalid_credentials') return null;
  if (err.reason === 'clock') return errorMessage(err);
  return 'The code is not right. Check that the time on your phone is right, and enter the newest code.';
}

/** The password rules of the policy, for the help under a new password. */
export function passwordRules(local: LocalMethod | null | undefined): string[] {
  const rules: string[] = [];
  if (local) {
    rules.push(`${local.minLength} to ${local.maxLength} characters`);
    if (local.composition === 'letters-and-digits') rules.push('At least one letter and one digit');
  }
  rules.push('Not a common password, and not your user name, your name or "meshi"');
  return rules;
}

/** A rule a new password broke (422 password_policy), as a list item: "Shorter than 15 characters". */
export function violationText(v: PolicyViolation): string {
  const m = v.message.trim();
  if (!m) return v.rule;
  return m.charAt(0).toUpperCase() + m.slice(1).replace(/\.$/, '');
}

/** What a person types who is asked for a code of their app again. */
export const RECOVERY_CODE_DOES_NOT_COUNT = 'Enter the 6 digits your app shows. A recovery code does not count here.';

/** The sentence for a code that meshi did not take, of a person it asks again. */
export function codeProblem(err: unknown): string {
  if (!(err instanceof ApiError)) return errorMessage(err);
  // Only a meshi from before this question, during an update: another one asked.
  if (err.status === 404) return 'The meshi that answered cannot check codes here yet: an update is under way. Try again in a minute.';
  if (err.status === 429) return `Too many attempts. Try again ${tryAgainIn(err.retryAfter)}.`;
  if (err.code === 'auth_unavailable') return 'meshi cannot check codes right now. Try again in a minute.';
  return errorMessage(err);
}
