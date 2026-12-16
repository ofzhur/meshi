// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import { checkInspection, checkPassword, emptyInspection, inspectionFormOf, inspectionInput, startNamespace, writableNamespaces } from './accountForm';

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
    expect(f).toMatchObject({ keyMode: 'keep', keySaved: true, passwordMode: 'keep', passwordSaved: true, password: '', user: 'admin', port: '2222' });
    expect(inspectionInput(f)).toEqual({ user: 'admin', port: 2222, auto: true });
    expect(inspectionFormOf({ ...saved, sshKeySecret: '' })).toMatchObject({ keyMode: 'none', keySaved: false });
    expect(inspectionFormOf(null)).toMatchObject({ enabled: true, keyMode: 'paste', passwordMode: 'set', passwordSaved: false });
  });

  it('sends null for a key or password taken away, and the opt-in only with a password', () => {
    const f = { ...inspectionFormOf(saved), keyMode: 'none' as const, passwordToNewHostKey: true };
    expect(inspectionInput(f)).toEqual({ user: 'admin', port: 2222, auto: true, sshPrivateKey: null, passwordToNewHostKey: true });
    expect(inspectionInput({ ...f, keyMode: 'keep', passwordMode: 'remove' })).toEqual({ user: 'admin', port: 2222, auto: true, password: null });
    // A new account has nothing to take away.
    const add = { ...emptyInspection(), enabled: true, keyMode: 'none' as const, password: 'pw', passwordToNewHostKey: true };
    expect(inspectionInput(add)).toEqual({ user: 'root', port: 22, auto: false, password: 'pw', passwordToNewHostKey: true });
    expect(inspectionInput({ ...add, password: '' })).toEqual({ user: 'root', port: 22, auto: false });
  });

  it('needs a key or a password, and a new password where one replaces the saved one', () => {
    const add = { ...emptyInspection(), enabled: true, keyMode: 'none' as const };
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
