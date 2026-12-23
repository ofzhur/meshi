// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { FAKE_KEYS, fakeKeyAtISP, fakeKeyName, fakeSSH } from '../test/fixtures';
import { ispKeyName, presentKeyAtISP } from './ispKey';

const md5 = FAKE_KEYS.first.md5;

describe("a key's name at the ISP", () => {
  it('stands alone where it ends with the digits of the key, else with the fingerprint', () => {
    expect(fakeKeyName('first', 'default', 'robot-main')).toBe('meshi-default-robot-main-0fd0d53a');
    expect(ispKeyName('meshi-default-robot-main-0fd0d53a', md5)).toBe('meshi-default-robot-main-0fd0d53a');
    // As meshi named keys before, and as a person does.
    expect(ispKeyName('meshi-default-robot-main', md5)).toBe(`meshi-default-robot-main (MD5 ${md5})`);
    expect(ispKeyName('0fd0d53a of the ops team', md5)).toBe(`0fd0d53a of the ops team (MD5 ${md5})`);
    // The digits of another key.
    expect(ispKeyName('meshi-default-robot-main-0fd0d53a', FAKE_KEYS.second.md5)).toBe(
      `meshi-default-robot-main-0fd0d53a (MD5 ${FAKE_KEYS.second.md5})`,
    );
  });
});

describe('the present key at the ISP', () => {
  const ssh = fakeSSH('first', 'default', 'robot-main', true);
  const entry = fakeKeyAtISP('first', 'default', 'robot-main');
  const other = fakeKeyAtISP('second', 'default', 'robot-main');

  it('is what the last sync found, else what meshi registered', () => {
    expect(presentKeyAtISP({ ssh: { ...ssh, atISP: { name: 'ops key', message: '' } }, keysAtISP: [entry] })).toEqual({
      text: `ops key (MD5 ${md5})`,
      on: '',
    });
    expect(presentKeyAtISP({ ssh, keysAtISP: [other, entry] })).toEqual({ text: 'meshi-default-robot-main-0fd0d53a', on: 'Dec 1, 2026' });
    expect(presentKeyAtISP({ ssh, keysAtISP: [{ ...entry, registeredAt: null }] })).toMatchObject({ on: '' });
  });

  it('is none for a key the ISP refused, for another key, and without a key', () => {
    expect(presentKeyAtISP({ ssh: { ...ssh, atISP: { name: '', message: 'refused' } }, keysAtISP: [] })).toBeNull();
    expect(presentKeyAtISP({ ssh, keysAtISP: [other] })).toBeNull();
    expect(presentKeyAtISP({ ssh: null, keysAtISP: [entry] })).toBeNull();
    const unread = { ...ssh, publicKey: '', fingerprintMD5: '', fingerprintSHA256: '', message: 'the Secret is not there' };
    expect(presentKeyAtISP({ ssh: unread, keysAtISP: [entry] })).toBeNull();
  });
});
