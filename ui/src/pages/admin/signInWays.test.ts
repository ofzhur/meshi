// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { SignInWay } from '../../api/admin';
import { wayText } from './signInWays';

const now = { codeValidForMinutes: 15, unaskedRefused: false };
const later = { codeValidForMinutes: 20, unaskedRefused: true };
const corp: SignInWay = { kind: 'provider', provider: 'corp', displayName: 'Example Corp', secondFactor: 'optional' };

const ENOUGH = 'an open session of theirs is enough.';
const REFUSED = 'meshi refuses these changes to them.';

describe('the words for a way to sign in', () => {
  it('says of local users whether everybody needs a second factor', () => {
    const required = wayText({ kind: 'local', secondFactor: 'required', askedAgain: 'code' }, now);
    expect(required.signIn).toContain('Nobody signs in without one.');
    expect(required.again).toBe('They give a code from the app, when the last one is older than 15 minutes.');
    expect(required.again).not.toContain(ENOUGH);

    const off: SignInWay = { kind: 'local', secondFactor: 'optional', turnedOff: 'flag', askedAgain: 'code', notAsked: 'no_app' };
    expect(wayText(off, now).signIn).toContain('nobody has to set one up');
    expect(wayText(off, now).again).toContain(`Who has none is not asked: ${ENOUGH}`);
    expect(wayText(off, later).again).toContain(`Who has none is not asked: ${REFUSED}`);
    expect(wayText(off, later).again).toContain('older than 20 minutes');
  });

  it('claims nothing for a provider that does not tell', () => {
    const github = wayText({ kind: 'provider', provider: 'github', displayName: 'GitHub', secondFactor: 'unseen', notAsked: 'provider' }, now);
    expect(github.who).toBe('GitHub');
    expect(github.signIn).toBe('A second factor is the matter of GitHub: meshi cannot see whether there was one.');
    expect(github.again).toBe(`meshi cannot ask them: ${ENOUGH}`);
  });

  it('says of a provider that tells whether meshi demands a second factor, and whom it asks again', () => {
    const demanded = wayText({ ...corp, secondFactor: 'required', maxAuthAge: '15m', askedAgain: 'sign_in' }, now);
    expect(demanded.signIn).toBe('Example Corp has to tell meshi of a second factor. Without one meshi lets nobody in.');
    expect(demanded.again).toBe(
      'They sign in at Example Corp again, when the last time is more than 15 minutes ago. Example Corp may answer that from a sign-in of up to 15m ago (maxAuthAge), without asking for anything.',
    );

    const seen = wayText({ ...corp, maxAuthAge: '12h', answersUnasked: true, askedAgain: 'sign_in', notAsked: 'not_shown' }, now);
    expect(seen.signIn).toContain('lets people in without one too');
    expect(seen.again).toContain('up to 12h ago (maxAuthAge), without asking for anything; that is longer than the 15 minutes of codeValidFor.');
    expect(seen.again).toContain(`Who came without a second factor is not asked: ${ENOUGH}`);

    const unasked = wayText({ ...corp, secondFactor: 'required', notAsked: 'no_max_auth_age' }, now);
    expect(unasked.again).toBe(`They are not asked, since the provider has no maxAuthAge: ${ENOUGH}`);
    expect(wayText({ ...corp, notAsked: 'no_max_auth_age' }, later).again).toContain(REFUSED);

    // While meshi gives terminals, a long maxAuthAge counts as nobody asked.
    expect(wayText({ ...corp, maxAuthAge: '12h', answersUnasked: true, notAsked: 'long_max_auth_age' }, later).again).toBe(
      `They are not asked, since Example Corp could answer from a sign-in of up to 12h ago (maxAuthAge), longer than the 20 minutes of codeValidFor: ${REFUSED}`,
    );
  });

  it('says that a shared token has no second factor, and cannot change access', () => {
    const t = wayText({ kind: 'token', secondFactor: 'none', notAsked: 'shared_token' }, now);
    expect(t).toEqual({ who: 'Shared tokens', signIn: 'The token alone: no name, no second factor.', again: 'A token cannot make these changes.' });
  });
});
