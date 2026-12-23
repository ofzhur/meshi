// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { ACQUISITION_STATES, type AccountInspection, type HostAcquisition, type HostDetail, type OperationState } from '../api/types';
import { accounts, hosts, ONE_STEP } from '../test/fixtures';
import { actionAfterLogin, keyTypeName, loginProblem, loginText, noLoginText, onlyPasswordKeptBack } from './login';

const host = (over: Partial<HostDetail>): HostDetail => ({ ...hosts()[0]!, ...over });

describe("a host's own login", () => {
  it('says how meshi logs in', () => {
    const login = { user: 'root', port: 22, hostKey: '' };
    expect(loginText({ ...login, auth: 'Password' })).toBe("this server's own: root, port 22, password");
    expect(loginText({ ...login, auth: 'Key', user: 'admin', port: 2222 })).toBe("this server's own: admin, port 2222, private key");
    expect(loginText({ ...login, auth: 'AccountKey' })).toBe("this server's own: root, port 22, the account's key");
  });

  it('says why it cannot be set now', () => {
    const at = '2026-12-12T10:00:00Z';
    const running = (state: OperationState) =>
      host({
        lastOperation: {
          id: 'op-1', action: 'inspect', state, message: '', requestedBy: 'meshi', requestedAt: at, startedAt: at, finishedAt: null, ...ONE_STEP,
        },
      });
    expect(loginProblem(host({ phase: 'Available', lastOperation: null }))).toBeNull();
    expect(loginProblem(running('Succeeded'))).toBeNull();
    expect(loginProblem(running('Pending'))).toBe('An operation is running on this host');
    expect(loginProblem(running('Running'))).toBe('An operation is running on this host');
    expect(loginProblem(host({ phase: 'Missing' }))).toContain('does not list this server any more');
  });

  it('says what is missing where meshi has nothing to log in with', () => {
    const login = { auth: 'AccountKey', user: 'root', port: 22, hostKey: '' } as const;
    const settings = 'the account has no inspection settings (an SSH key or password).';
    const key = "this server's login uses the account's SSH key, and the account has none.";
    expect(noLoginText(host({ login: null }), true)).toBe(`${settings} Set a login for this server, or add them in the account's settings.`);
    expect(noLoginText(host({ login }), true)).toBe(`${key} Change the login, or give the account a key.`);
    // Where no login can be set, nobody is told to set one.
    for (const [phase, canUpdate] of [['Available', false], ['Archived', true], ['Missing', true]] as const) {
      expect(noLoginText(host({ login: null, phase }), canUpdate)).toBe(`${settings} Add them in the account's settings.`);
      expect(noLoginText(host({ login, phase }), canUpdate)).toBe(`${key} Give the account a key.`);
    }
  });

  it('asks for an acquisition only where the host still needs one', () => {
    const action = (state: HostAcquisition['state']) => actionAfterLogin({ state, arrival: '' });
    expect((['waiting', 'failed', 'ruledOut'] as const).map(action)).toEqual(['acquire', 'acquire', 'acquire']);
    expect((['acquired', 'overridden', 'grandfathered', 'notRequired', 'inProgress', ''] as const).map(action)).toEqual(
      Array(6).fill('inspect'),
    );
  });

  it('asks to look at a server that was there before, whatever its acquisition is', () => {
    expect(['', ...ACQUISITION_STATES].map((state) => actionAfterLogin({ state: state as HostAcquisition['state'], arrival: 'Before' }))).toEqual(
      Array(ACQUISITION_STATES.length + 1).fill('inspect'),
    );
  });

  it("is needed where meshi keeps the account's password back, and has nothing else", () => {
    const account = accounts().find((a) => a.name === 'robot-main')!;
    const keptBack = (settings: Partial<AccountInspection> | null, host: Partial<HostDetail> = {}) =>
      onlyPasswordKeptBack(
        { login: null, inspection: null, ...host },
        { ...account, inspection: settings && { ...account.inspection!, sshKeySecret: '', passwordSet: true, passwordToNewHostKey: false, ...settings } },
      );
    expect(keptBack({})).toBe(true);
    expect(keptBack({ passwordToNewHostKey: true })).toBe(false);
    expect(keptBack({ sshKeySecret: 'account-robot-ssh' })).toBe(false);
    expect(keptBack({ passwordSet: false })).toBe(false);
    expect(keptBack(null)).toBe(false);
    expect(keptBack({}, { login: { auth: 'Password', user: 'root', port: 22, hostKey: '' } })).toBe(false);
    expect(keptBack({}, { inspection: hosts().find((h) => h.inspection?.hostKey)!.inspection })).toBe(false);
    expect(onlyPasswordKeptBack({ login: null, inspection: null }, undefined)).toBe(false);
  });

  it("calls a key's type what ssh-keygen calls it", () => {
    expect(['ssh-ed25519', 'ecdsa-sha2-nistp256', 'ssh-rsa', 'rsa-sha2-512', 'ssh-example'].map(keyTypeName)).toEqual([
      'ED25519',
      'ECDSA',
      'RSA',
      'RSA',
      'ssh-example',
    ]);
  });
});
