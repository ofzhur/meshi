// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import {
  checkInspection,
  checkPassword,
  emptyInspection,
  inspectionFormOf,
  inspectionInput,
  mayTrustNewHostKey,
  startNamespace,
  writableNamespaces,
} from './accountForm';

const info = { defaultNamespace: 'default', namespaces: ['lab', 'default', 'team-b'] };

describe('namespaces for a new account', () => {
  it('offers every known namespace to a principal with accounts.write in all', () => {
    expect(writableNamespaces({ all: true, names: [] }, info)).toEqual(['default', 'lab', 'team-b']);
    expect(writableNamespaces({ all: true, names: [] }, { defaultNamespace: 'meshi', namespaces: [] })).toEqual(['meshi']);
  });

  it('offers only the namespaces where accounts.write is held', () => {
    expect(writableNamespaces({ all: false, names: ['lab'] }, info)).toEqual(['lab']);
  });

  it('starts in the namespace shown, else the default, else the first allowed', () => {
    const all = { all: true, names: [] };
    expect(startNamespace('lab', all, info)).toBe('lab');
    expect(startNamespace('', all, info)).toBe('default');
    const lab = { all: false, names: ['lab', 'team-b'] };
    expect(startNamespace('team-b', lab, info)).toBe('team-b');
    expect(startNamespace('default', lab, info)).toBe('lab');
    expect(startNamespace('', lab, info)).toBe('lab');
    expect(startNamespace('', { all: false, names: ['default', 'lab'] }, info)).toBe('default');
  });
});

describe('the inspection form', () => {
  const saved = { sshKeySecret: 'robot-main-ssh', passwordSet: true, passwordToNewHostKey: false, user: 'admin', port: 2222, auto: true };

  it('starts from the saved settings without the key or the password', () => {
    const f = inspectionFormOf(saved);
    expect(f).toMatchObject({
      saved: true,
      keyMode: 'keep',
      keySaved: true,
      passwordMode: 'keep',
      passwordSaved: true,
      password: '',
      user: 'admin',
      port: '2222',
    });
    expect(inspectionInput(f, 'hetzner-robot')).toEqual({ user: 'admin', port: 2222, auto: true });
    expect(inspectionFormOf({ ...saved, sshKeySecret: '' })).toMatchObject({ keyMode: 'none', keySaved: false });
    expect(inspectionFormOf(null)).toEqual(emptyInspection());
  });

  it('starts new settings on, not automatic, with a key meshi makes: the key left out of the request', () => {
    const f = emptyInspection();
    expect(f).toMatchObject({ enabled: true, saved: false, keyMode: 'generate', passwordMode: 'set', auto: false });
    expect(checkInspection(f)).toEqual({});
    expect(inspectionInput(f, 'hetzner-robot')).toEqual({ user: 'root', port: 22, auto: false });
  });

  it('sends null for a key or password taken away, and the opt-in only with a password', () => {
    const f = { ...inspectionFormOf(saved), keyMode: 'none' as const, passwordToNewHostKey: true };
    expect(inspectionInput(f, 'hetzner-robot')).toEqual({ user: 'admin', port: 2222, auto: true, sshPrivateKey: null, passwordToNewHostKey: true });
    expect(inspectionInput({ ...f, keyMode: 'keep', passwordMode: 'remove' }, 'hetzner-robot')).toEqual({ user: 'admin', port: 2222, auto: true, password: null });
    // New settings without a key say so: left out, meshi would make one.
    const add = { ...emptyInspection(), keyMode: 'none' as const, password: 'pw', passwordToNewHostKey: true };
    expect(inspectionInput(add, 'hetzner-robot')).toEqual({ user: 'root', port: 22, auto: false, sshPrivateKey: null, password: 'pw', passwordToNewHostKey: true });
    // Saved settings without a key have none to take away.
    expect(inspectionInput(inspectionFormOf({ ...saved, sshKeySecret: '' }), 'hetzner-robot')).toEqual({ user: 'admin', port: 2222, auto: true });
  });

  it('sends the opt-in with a key only on Hetzner Cloud, whose rescue system it lets meshi into', () => {
    const f = { ...inspectionFormOf({ ...saved, passwordSet: false }), passwordToNewHostKey: true };
    expect(mayTrustNewHostKey(f, 'hetzner-cloud')).toBe(true);
    expect(inspectionInput(f, 'hetzner-cloud')).toEqual({ user: 'admin', port: 2222, auto: true, passwordToNewHostKey: true });
    expect(mayTrustNewHostKey(f, 'hetzner-robot')).toBe(false);
    expect(inspectionInput(f, 'hetzner-robot')).toEqual({ user: 'admin', port: 2222, auto: true });
    // Neither a key nor a password: nothing to trust a host key with.
    expect(mayTrustNewHostKey({ ...f, keyMode: 'none' }, 'hetzner-cloud')).toBe(false);
  });

  it('needs a key or a password, and a new password where one replaces the saved one', () => {
    const add = { ...emptyInspection(), keyMode: 'none' as const };
    expect(checkInspection(add)).toEqual({ inspection: 'give a key, a password or both: meshi logs in with one of them' });
    expect(checkInspection({ ...add, password: 'pw' })).toEqual({});
    const edit = { ...inspectionFormOf(saved), passwordMode: 'set' as const };
    expect(checkInspection(edit)).toEqual({ 'inspection.password': 'enter the new password' });
    expect(checkInspection({ ...edit, passwordMode: 'remove' })).toEqual({});
    expect(checkInspection({ ...edit, passwordMode: 'remove', keyMode: 'none' })).toHaveProperty('inspection');
  });

  it('checks a password as the API does, without naming it', () => {
    expect(checkPassword('correct horse battery staple')).toBeNull();
    expect(checkPassword(' spaces at the ends ')).toBeNull();
    expect(checkPassword('line\nbreak')).toBe('must not hold control characters (line breaks, tabs)');
    expect(checkPassword('\ttab')).toBe('must not hold control characters (line breaks, tabs)');
    expect(checkPassword('x'.repeat(1024))).toBeNull();
    expect(checkPassword('x'.repeat(1025))).toBe('must be at most 1024 bytes, not 1025');
    // bytes, not characters
    expect(checkPassword('é'.repeat(513))).toBe('must be at most 1024 bytes, not 1026');
  });
});
