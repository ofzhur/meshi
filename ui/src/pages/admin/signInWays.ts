// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// What the settings page says of each way to sign in. Who is asked again, and
// who cannot be, comes from the API (GET /api/v1/auth/settings): these are only
// the words for it.

import type { SignInSettings, SignInWay } from '../../api/admin';
import { plural } from '../../lib/format';

export interface WayText {
  /** Who signs in this way. */
  who: string;
  /** What stands beside the first factor at the sign-in. */
  signIn: string;
  /** What meshi asks for before a change of access, and whom it cannot ask. */
  again: string;
}

/** The words for one way to sign in. */
export function wayText(way: SignInWay, settings: Pick<SignInSettings, 'codeValidForMinutes' | 'unaskedRefused'>): WayText {
  const age = plural(settings.codeValidForMinutes, 'minute');
  const session = settings.unaskedRefused ? 'meshi refuses these changes to them.' : 'an open session of theirs is enough.';
  switch (way.kind) {
    case 'local': {
      const code = `a code from the app, when the last one is older than ${age}.`;
      return way.secondFactor === 'required'
        ? {
            who: 'Local users',
            signIn: 'A password, and a code from an authenticator app or a recovery code. Nobody signs in without one.',
            again: `They give ${code}`,
          }
        : {
            who: 'Local users',
            signIn: 'A password. Who has set up an authenticator app gives a code too; nobody has to set one up.',
            again: `Who has an app gives ${code} Who has none is not asked: ${session}`,
          };
    }
    case 'token':
      return {
        who: 'Shared tokens',
        signIn: 'The token alone: no name, no second factor.',
        again: 'A token cannot make these changes.',
      };
    default: {
      const name = way.displayName || way.provider || 'the provider';
      return { who: name, signIn: providerSignIn(way, name), again: providerAgain(way, name, age, session) };
    }
  }
}

function providerSignIn(way: SignInWay, name: string): string {
  switch (way.secondFactor) {
    case 'required':
      return `${name} has to tell meshi of a second factor. Without one meshi lets nobody in.`;
    case 'unseen':
      return `A second factor is the matter of ${name}: meshi cannot see whether there was one.`;
    default:
      return `meshi sees a second factor when ${name} tells of it, and lets people in without one too.`;
  }
}

function providerAgain(way: SignInWay, name: string, age: string, session: string): string {
  if (!way.askedAgain) {
    if (way.notAsked === 'no_max_auth_age') return `They are not asked, since the provider has no maxAuthAge: ${session}`;
    if (way.notAsked === 'long_max_auth_age')
      return `They are not asked, since ${name} could answer from a sign-in of up to ${way.maxAuthAge} ago (maxAuthAge), longer than the ${age} of codeValidFor: ${session}`;
    return `meshi cannot ask them: ${session}`;
  }
  const parts = [`They sign in at ${name} again, when the last time is more than ${age} ago.`];
  if (way.maxAuthAge) {
    parts.push(
      `${name} may answer that from a sign-in of up to ${way.maxAuthAge} ago (maxAuthAge), without asking for anything${way.answersUnasked ? `; that is longer than the ${age} of codeValidFor.` : '.'}`,
    );
  }
  if (way.notAsked) parts.push(`Who came without a second factor is not asked: ${session}`);
  return parts.join(' ');
}
