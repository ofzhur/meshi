// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// The account's setting spec.acquisition.rescue: whether a host is Available
// only while its server waits in the ISP's rescue system (docs/accounts.md,
// "Servers that wait in the rescue system").

import type { Account, AccountRescue, AcquisitionInput, Host, RescueState } from '../api/types';
import { dayAndTime } from './decision';
import { plural } from './format';
import { providerLabel } from './providers';

/**
 * How the box for it starts in the add dialog, of an account that has its hosts
 * examined and an SSH key, as rescueForNewAccounts in
 * internal/apiserver/rescue.go has it for one that is made through the API; a
 * test holds the two together. No account that is there already gets it.
 */
export const RESCUE_FOR_NEW_ACCOUNTS = true;

/** What an account says whose answer has no word of it: an older meshi's, which takes no answer to the question either. */
const UNTOLD: AccountRescue = {
  required: null,
  answered: true,
  newServers: false,
  newSince: null,
  newProblem: '',
  trustFirstHostKey: false,
  problem: '',
  counts: { Ready: 0, Moving: 0, NoAnswer: 0, NotThere: 0 },
  openToOldKey: [],
  movesAnHour: null,
  syncRequestsAnHour: null,
};

/** The setting, and where the account's servers are. */
export function rescueOf(account: Pick<Account, 'acquisition'>): AccountRescue {
  // (an older meshi says nothing of new servers)
  return { ...UNTOLD, ...account.acquisition?.rescue };
}

/** Whether the account's hosts are Available only while their servers wait in the rescue system. */
export function requiresRescue(account: Pick<Account, 'acquisition'>): boolean {
  return rescueOf(account).required === true;
}

/** Whether meshi moves a new server of the account into the rescue system by itself. */
export function takesNewServers(account: Pick<Account, 'acquisition'> | undefined): boolean {
  return account !== undefined && requiresRescue(account) && rescueOf(account).newServers;
}

/** Which servers meshi moves there by itself in such an account: those that come after it knew the ones it has, or why none; '' where none waits there at all, and the account says why. */
export function newServersText(account: Account, now?: number): string {
  const { newSince, newProblem, problem } = rescueOf(account);
  if (problem) return '';
  if (account.paused) return 'The account is paused: a server that comes meanwhile waits for you.';
  if (newProblem) return `meshi moves no new server there by itself: ${newProblem}.`;
  if (newSince) return `meshi moves a new server there by itself: one that comes after ${dayAndTime(newSince, now)}.`;
  const first = account.hosts === 0 ? ' The account has no server yet: the first ones wait for you.' : '';
  return `meshi moves no new server there by itself yet: first it has to list the same servers twice, at least 10 minutes apart.${first}`;
}

/** Whether a host's server may run a rescue system that lets in the key the account had, and not the one it has now. */
export function mayLetOldKeyIn(host: Pick<Host, 'name'>, account: Account | undefined): boolean {
  return account !== undefined && rescueOf(account).openToOldKey.includes(host.name);
}

/** Whether a host's server is ready in such a rescue system. */
export function readyForOldKey(host: Pick<Host, 'name' | 'rescue'>, account: Account | undefined): boolean {
  return host.rescue?.state === 'Ready' && mayLetOldKeyIn(host, account);
}

/** What the ISP of an account cannot do that waiting needs, as RescueSettingProblem; '' for nothing, or while nobody knows. */
export function ispLacks({ type, capabilities }: Pick<Account, 'type' | 'capabilities'>): string {
  if (capabilities.length === 0) return '';
  if (!capabilities.includes('rescue')) return `${providerLabel(type)} has no rescue system that meshi can start`;
  return capabilities.includes('power') ? '' : `${providerLabel(type)} has no power control`;
}

export const NO_KEY = 'The account has no SSH key, and the rescue system lets nobody in without one';

/**
 * Whether to ask what Available is to mean in an account: nobody answered yet,
 * it has hosts, and its ISP can have servers wait. One answer for each account
 * ends that.
 */
export function asksAboutRescue(account: Account): boolean {
  return !rescueOf(account).answered && account.hosts > 0 && ispLacks(account) === '';
}

/** The answer "leave it as it is": the account's acquisition stays. */
export function leaveAsItIs(account: Pick<Account, 'acquisition'>): AcquisitionInput {
  return { enabled: account.acquisition?.enabled ?? false, rescue: { required: false } };
}

/** What ?setting= of the accounts page says to open an account's dialog at the box for it. */
export const RESCUE_SETTING = 'rescue';

/** The accounts page with the edit dialog of an account open, at that box. */
export function rescueSettingPath(account: Pick<Account, 'namespace' | 'name'>): string {
  return `${accountSettingsPath(account)}&setting=${RESCUE_SETTING}`;
}

/** The accounts page with the edit dialog of an account open. */
export function accountSettingsPath(account: Pick<Account, 'namespace' | 'name'>): string {
  return `/accounts?edit=${encodeURIComponent(account.namespace)}/${encodeURIComponent(account.name)}`;
}

/** The query that lists hosts by where their servers are, seen from the rescue system: of one account, or all. */
export function rescueQuery(state: RescueState, filter: { namespace?: string; account?: string }): string {
  const parts = [
    filter.namespace ? `namespace=${encodeURIComponent(filter.namespace)}` : '',
    filter.account ? `account=${encodeURIComponent(filter.account)}` : '',
    `rescue=${state}`,
  ];
  return `/?${parts.filter(Boolean).join('&')}`;
}

/** What n servers of a state do: "9 ready", "1 does not answer". */
export function countText(state: RescueState, n: number): string {
  switch (state) {
    case 'Ready':
      return `${n} ready`;
    case 'Moving':
      return `${n} moving`;
    case 'NoAnswer':
      return `${n} ${n === 1 ? 'does' : 'do'} not answer`;
    case 'NotThere':
      return `${n} not there`;
  }
}

/**
 * How many of the 200 requests one sync an hour may take for a move to have what
 * it needs, as MovesAnHour in api/v1alpha1/moves.go: with more, no longer sync
 * interval helps.
 */
const ONE_SYNC = 170;

/** The requests that one sync of an account takes. */
function oneSync(account: Account): number {
  return account.hosts + 1 + (account.inspection?.registerKey ? 1 : 0);
}

/**
 * How many moves an hour an account of Hetzner Robot has room for that syncs once
 * an hour, as MovesAnHour in api/v1alpha1/moves.go: 160 requests are for the
 * syncs and the moves, and a move is taken to need 20.
 */
export function movesWithOneSync(account: Account): number {
  const each = oneSync(account);
  return each > ONE_SYNC ? 0 : Math.max(1, Math.floor((160 - each) / 20));
}

/** Whether no move of the account ever starts, however seldom it syncs: it has too many servers for Robot's limit. */
export function neverMoves(account: Account): boolean {
  return rescueOf(account).movesAnHour === 0 && oneSync(account) > ONE_SYNC;
}

/** Why none does, in a sentence without its full stop. */
export function noMovesText(account: Account): string {
  return `meshi cannot move servers of its account: Robot allows 200 requests an hour, and each time that meshi lists its ${plural(account.hosts, 'server')} takes ${oneSync(account)} of them`;
}

/**
 * How many moves of the account start in an hour at most, and why; that none does,
 * and what helps; '' where its ISP sets no limit that matters.
 */
export function movesText(account: Account): string {
  const { movesAnHour, syncRequestsAnHour } = rescueOf(account);
  if (movesAnHour === null || syncRequestsAnHour === null) return '';
  const why = `Robot allows 200 requests an hour, and listing ${plural(account.hosts, 'server')} takes ${syncRequestsAnHour} of them.`;
  if (movesAnHour > 0) return `At most ${plural(movesAnHour, 'move')} an hour: ${why}`;
  return `No move starts: ${why} ${neverMoves(account) ? 'No sync interval leaves room for one.' : 'Set a longer sync interval.'}`;
}
