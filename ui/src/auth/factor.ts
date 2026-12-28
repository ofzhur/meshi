// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The second factor, asked for again. For what lets somebody in or gives a
// right meshi wants a proof from the last minutes: a code of the person's app,
// or another sign-in at their identity provider. For it the page gets a ticket,
// which goes with the requests after that (docs/security.md). The page keeps it
// in its memory and shares it with the other tabs of its address; it is in no
// storage and no address. When the ticket is over is for meshi to say, not for
// this computer's clock.

import { ApiError, type ApiClient, type FactorKeeper, type FactorWay } from '../api/client';
import type { FactorTicket, Session } from '../api/types';
import { principalName } from './principal';

export const FACTOR_CHANNEL = 'meshi.factor';
/** How long a tab waits for another one that has a ticket. */
export const ASK_TABS_MS = 300;
/** Where a sign-in comes back to that was made for the ticket, in a tab of its own (SignedInAgainPage). */
export const SIGNED_IN_AGAIN = '/signed-in-again';

/** What the proof is for. */
export interface FactorPurpose {
  /** The word for the audit log. */
  for: string;
  /** Goes on "To …": "create a user". */
  what: string;
}

/** What the person is asked: a code of their app, or another sign-in at their provider. */
export interface FactorQuestion {
  way: FactorWay;
  purpose: FactorPurpose;
  /** Somebody else signed in meanwhile, in another tab of this browser: their user name. */
  otherUser?: string;
}

/** What each request that meshi asks for is, for the person and for the audit log. */
const PURPOSES: [method: string, path: RegExp, purpose: FactorPurpose][] = [
  ['POST', /^\/rolebindings$/, { for: 'role-binding', what: 'give a role' }],
  ['PUT', /^\/rolebindings\//, { for: 'role-binding', what: 'change who has a role' }],
  ['POST', /^\/users$/, { for: 'new-user', what: 'create a user' }],
  ['PATCH', /^\/users\//, { for: 'enable-user', what: 'enable a user' }],
  [
    'DELETE',
    /^\/users\//,
    { for: 'delete-user', what: 'delete a user who is disabled or inactive, whom their provider may let in again after that' },
  ],
  ['POST', /^\/users\/[^/]+\/password-reset$/, { for: 'password-reset', what: "reset somebody's password" }],
  ['POST', /^\/users\/[^/]+\/mfa-reset$/, { for: 'factor-reset', what: "reset somebody's two-factor authentication" }],
  ['POST', /^\/users\/[^/]+\/reactivate$/, { for: 'reactivate-user', what: 'reactivate a user' }],
];

/** What a request is for; a general word for one this page does not know. */
export function purposeOf(method: string, path: string): FactorPurpose {
  return PURPOSES.find(([m, re]) => m === method && re.test(path))?.[2] ?? { for: 'change', what: 'do this' };
}

/**
 * Whether err says that this person gets no ticket, whatever they do. A change
 * is sent without one then: whether that is enough is for meshi to say.
 */
export function givesNoTicket(err: unknown): err is ApiError {
  return err instanceof ApiError && err.code === 'second_factor_unavailable' && err.reason !== 'sign_in';
}

/** What the tabs of one address tell each other. */
type FactorMessage =
  /** A tab has no ticket: it was opened now, or was asked for one. */
  | { type: 'wanted' }
  /** user signed in again at their provider, and that gives no ticket. */
  | { type: 'none'; user: string }
  /** The ticket of a tab, the answer or a new one, and whose it is: the name of the user. */
  | { type: 'known'; ticket: string; user: string };

function isFactorMessage(v: unknown): v is FactorMessage {
  if (typeof v !== 'object' || v === null) return false;
  const m = v as { type?: unknown; ticket?: unknown; user?: unknown };
  if (m.type === 'wanted') return true;
  if (typeof m.user !== 'string') return false;
  return m.type === 'none' || (m.type === 'known' && typeof m.ticket === 'string' && m.ticket !== '');
}

/** Keeps the ticket of this tab, and asks for one when meshi wants it. */
export class Factors implements FactorKeeper {
  private value: string | null = null;
  /** Who is signed in in this tab; null before it knows. */
  private user: string | null = null;
  private channel: BroadcastChannel | null = null;
  /** Tickets meshi refused: another tab may still offer one. */
  private readonly refused = new Set<string>();
  /** The proof under way: requests that need one meanwhile wait for the same. */
  private proving: Promise<boolean> | null = null;
  private heard: ((ticket: string) => void) | null = null;
  private question: FactorQuestion | null = null;
  private answer: ((given: boolean) => void) | null = null;
  private readonly listeners = new Set<() => void>();
  /** The session whose sign-in this tab asked a ticket for, and what came of it. */
  private signIn: { session: string; got: Promise<ApiError | null> } | null = null;

  /** Starts to talk to the other tabs; without a BroadcastChannel each tab asks for itself. */
  open(): void {
    if (this.channel || typeof BroadcastChannel === 'undefined') return;
    try {
      this.channel = new BroadcastChannel(FACTOR_CHANNEL);
    } catch {
      return;
    }
    this.channel.onmessage = (e: MessageEvent) => {
      if (isFactorMessage(e.data)) this.hear(e.data);
    };
  }

  close(): void {
    this.channel?.close();
    this.channel = null;
  }

  ticket(): string | null {
    return this.value;
  }

  /** Keeps a ticket that meshi gave this tab, and tells the other tabs. */
  keep(t: FactorTicket): void {
    this.setValue(t.ticket);
    this.tell();
    this.settle(true);
  }

  /**
   * Whether this tab has a ticket now, its own or one that another tab still has:
   * for a page that shows its own question, and asks nobody who need not answer.
   */
  async look(): Promise<boolean> {
    return this.value !== null || (await this.fromTabs()) || this.value !== null;
  }

  /** meshi refused this ticket: it counts in no tab any more. */
  refuse(ticket: string): void {
    this.refused.add(ticket);
    if (this.value === ticket) this.setValue(null);
  }

  /**
   * Says who is signed in in this tab: only their tickets count here. A tab that
   * comes without a ticket asks the others for theirs at once: they may be
   * closed by the time it needs one.
   */
  setUser(user: string | null): void {
    if (user === this.user) return;
    this.user = user;
    if (user !== null && this.value === null) this.post({ type: 'wanted' });
    else this.tell();
  }

  /** Forgets the ticket: the session is over, or another one begins. A question that is open is declined. */
  forget(): void {
    this.setValue(null);
    this.user = null;
    this.signIn = null;
    this.settle(false);
  }

  /** The question for the person now; null for none. For useSyncExternalStore, with subscribe. */
  readonly asked = (): FactorQuestion | null => this.question;

  /** Says when the question or the ticket is another one. */
  readonly subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  /** The person does not answer the question: what asked for it is not done. */
  readonly decline = (): void => this.settle(false);

  /**
   * Gets a ticket for purpose: the one of another tab, else what the person
   * answers. sent is the ticket that meshi just refused. True when the request
   * goes again, which is without a ticket when the person's new sign-in gives
   * none. False when the person declines.
   */
  prove(way: FactorWay, purpose: FactorPurpose, sent: string | null): Promise<boolean> {
    if (sent !== null) this.refuse(sent);
    // Another request or another tab got one meanwhile.
    if (this.value !== null) return Promise.resolve(true);
    this.proving ??= this.fromTabs()
      .then((got) => got || this.ask({ way, purpose }))
      .finally(() => {
        this.proving = null;
      });
    return this.proving;
  }

  /** prove for a request that meshi just refused. */
  proveFor(method: string, path: string, way: FactorWay, sent: string | null): Promise<boolean> {
    return this.prove(way, purposeOf(method, path), sent);
  }

  /**
   * After a sign-in at a provider: gets its ticket, which meshi gives in the
   * first minute. Once for each session; null when it came, else why not.
   */
  afterSignIn(client: ApiClient, session: string, purpose: string): Promise<ApiError | null> {
    if (this.signIn?.session !== session) {
      this.signIn = {
        session,
        got: client.proveFactor({ for: purpose }).then(
          () => null,
          (err: unknown) => {
            // A change that waits in another tab for this sign-in goes on.
            if (givesNoTicket(err) && this.user !== null) this.post({ type: 'none', user: this.user });
            return err as ApiError;
          },
        ),
      };
    }
    return this.signIn.got;
  }

  /**
   * The person is back at the question for another sign-in, and no other tab said
   * what came of it: asks meshi. The tabs share the cookie, so it reads who is
   * signed in after that: the change is not done as somebody else.
   */
  async back(client: ApiClient): Promise<void> {
    const question = this.question;
    if (question?.way !== 'sign_in' || question.otherUser !== undefined) return;
    let ticket: FactorTicket | null = null;
    let without = false;
    let session: Session | null;
    try {
      ticket = await client.factorTicket({ for: question.purpose.for });
    } catch (err) {
      without = givesNoTicket(err);
    }
    try {
      session = await client.session();
    } catch {
      return;
    }
    // Answered meanwhile, by another tab or by the person.
    if (!session || this.question !== question) return;
    if (session.principal.user !== this.user) {
      this.setQuestion({ ...question, otherUser: session.principal.user ?? principalName(session.principal) });
    } else if (ticket) this.keep(ticket);
    else if (without) this.settle(true);
    // Else they have not signed in again yet, and the question stays.
  }

  private fromTabs(): Promise<boolean> {
    if (!this.channel) return Promise.resolve(false);
    return new Promise((resolve) => {
      const done = (got: boolean) => {
        clearTimeout(timer);
        this.heard = null;
        resolve(got);
      };
      const timer = setTimeout(() => done(this.value !== null), ASK_TABS_MS);
      this.heard = (ticket) => {
        this.setValue(ticket);
        done(true);
      };
      this.post({ type: 'wanted' });
    });
  }

  private ask(question: FactorQuestion): Promise<boolean> {
    return new Promise((resolve) => {
      this.answer = resolve;
      this.setQuestion(question);
    });
  }

  private settle(given: boolean): void {
    const answer = this.answer;
    this.answer = null;
    if (this.question) this.setQuestion(null);
    answer?.(given);
  }

  private setQuestion(q: FactorQuestion | null): void {
    this.question = q;
    for (const l of this.listeners) l();
  }

  private setValue(ticket: string | null): void {
    if (this.value === ticket) return;
    this.value = ticket;
    for (const l of this.listeners) l();
  }

  private hear(m: FactorMessage): void {
    if (m.type === 'wanted') {
      this.tell();
      return;
    }
    if (this.user === null) return;
    if (m.user !== this.user) {
      // The tabs share the cookie: this one is not its user's any more.
      if (this.question) this.setQuestion({ ...this.question, otherUser: m.user });
      return;
    }
    if (m.type === 'none') {
      if (this.question?.way === 'sign_in') this.settle(true);
      return;
    }
    if (this.refused.has(m.ticket)) return;
    if (this.heard) this.heard(m.ticket);
    else {
      this.setValue(m.ticket);
      this.settle(true);
    }
  }

  /** Tells the other tabs of the ticket of this one, if it has one. */
  private tell(): void {
    if (this.value !== null && this.user !== null) this.post({ type: 'known', ticket: this.value, user: this.user });
  }

  private post(m: FactorMessage): void {
    try {
      this.channel?.postMessage(m);
    } catch {
      // Closed: the page is going away.
    }
  }
}

/**
 * Whether the page asks for the ticket of a sign-in at a provider: one that
 * showed a second factor and is not long ago. The clock here may be wrong by
 * some minutes; meshi counts the minute itself.
 */
export function signedInJustNow(s: Session | null, now: number = Date.now()): boolean {
  if (!s?.session || s.principal.method !== 'oidc' || !s.principal.mfa) return false;
  return Math.abs(now - Date.parse(s.session.createdAt)) < 5 * 60_000;
}
