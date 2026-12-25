// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { Account, AccountRescue } from '../api/types';
import { accounts, acquisitionSetting } from '../test/fixtures';
import { asksAboutRescue, countText, ispLacks, leaveAsItIs, movesText, requiresRescue, rescueOf, rescueQuery, rescueSettingPath } from './rescueSetting';

/** robot-main with the setting as given, and with other fields. */
const account = (rescue: Partial<AccountRescue>, over: Partial<Account> = {}): Account => ({
  ...accounts().find((a) => a.name === 'robot-main')!,
  acquisition: acquisitionSetting({ enabled: true }, rescue),
  ...over,
});

describe("the account's setting for the rescue system", () => {
  it('asks about an account that nobody answered for, that has hosts, and whose provider can', () => {
    expect(asksAboutRescue(account({}))).toBe(true);
    expect(asksAboutRescue(account({ required: false }))).toBe(false);
    expect(asksAboutRescue(account({ required: true }))).toBe(false);
    expect(asksAboutRescue(account({}, { hosts: 0 }))).toBe(false);
    expect(asksAboutRescue(account({}, { capabilities: ['inventory', 'power'] }))).toBe(false);
    // The capabilities come with the first sync.
    expect(asksAboutRescue(account({}, { capabilities: [] }))).toBe(true);
  });

  it('asks nothing of a meshi that has no such setting, and tells nothing of it', () => {
    const { rescue, ...older } = acquisitionSetting({ enabled: true });
    expect(rescue).toBeDefined();
    for (const acquisition of [null, older]) {
      const a = account({}, { acquisition });
      expect(rescueOf(a)).toMatchObject({ required: null, openToOldKey: [], problem: '' });
      expect(requiresRescue(a)).toBe(false);
      expect(asksAboutRescue(a)).toBe(false);
      expect(movesText(a)).toBe('');
    }
  });

  it('is answered with "leave it as it is" without touching the acquisition', () => {
    expect(leaveAsItIs(account({}))).toEqual({ enabled: true, rescue: { required: false } });
    expect(leaveAsItIs(account({}, { acquisition: null }))).toEqual({ enabled: false, rescue: { required: false } });
  });

  it('says what the provider lacks', () => {
    const of = (capabilities: string[]) => ispLacks({ type: 'hetzner-cloud', capabilities });
    expect(of(['inventory', 'power'])).toBe('Hetzner Cloud has no rescue system that meshi can start');
    expect(of(['inventory', 'rescue'])).toBe('Hetzner Cloud has no power control');
    expect(of(['power', 'rescue'])).toBe('');
    expect(of([])).toBe('');
  });

  it('leads to the setting and to the hosts', () => {
    expect(rescueSettingPath({ namespace: 'lab', name: 'robot-lab' })).toBe('/accounts?edit=lab/robot-lab&setting=rescue');
    expect(rescueQuery('Ready', { namespace: 'lab', account: 'robot-lab' })).toBe('/?namespace=lab&account=robot-lab&rescue=Ready');
    expect(rescueQuery('NotThere', { namespace: '' })).toBe('/?rescue=NotThere');
  });

  it('counts in words', () => {
    expect((['Ready', 'Moving', 'NoAnswer', 'NotThere'] as const).map((s) => countText(s, 2))).toEqual(['2 ready', '2 moving', '2 do not answer', '2 not there']);
    expect(countText('NoAnswer', 1)).toBe('1 does not answer');
  });

  it('says how many moves an hour the requests to Robot leave', () => {
    expect(movesText(account({ movesAnHour: 5, syncRequestsAnHour: 52 }, { hosts: 12 }))).toBe(
      'At most 5 moves an hour: Robot allows 200 requests an hour, and listing 12 servers takes 52 of them.',
    );
    expect(movesText(account({ movesAnHour: 1, syncRequestsAnHour: 164 }, { hosts: 40 }))).toMatch(/^At most 1 move an hour: /);
    expect(movesText(account({}))).toBe('');
  });

  it('says that no move starts where the syncs leave no room for one, and what helps', () => {
    const none = (hosts: number, syncRequestsAnHour: number, registerKey = false) =>
      movesText(account({ movesAnHour: 0, syncRequestsAnHour }, { hosts, inspection: { ...account({}).inspection!, registerKey } }));
    expect(none(48, 196)).toBe(
      'No move starts: Robot allows 200 requests an hour, and listing 48 servers takes 196 of them. Set a longer sync interval.',
    );
    expect(none(169, 340)).toMatch(/ Set a longer sync interval\.$/);
    expect(none(169, 171, true)).toMatch(/ No sync interval leaves room for one\.$/);
    expect(none(180, 181)).toMatch(/ takes 181 of them\. No sync interval leaves room for one\.$/);
  });
});
