// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { HostKeyAnswer } from '../../api/types';
import { checkLoginForm, keyViewOf, loginFormOf, loginInput, portOf, saveButton, type KeyView, type LoginForm } from './loginForm';

const KEY = `SHA256:${'A'.repeat(43)}`;
const OTHER = `SHA256:${'B'.repeat(43)}`;

const form = (over: Partial<LoginForm> = {}): LoginForm => ({ ...loginFormOf(null), password: 'example-password-1', ...over });
const answer = (over: Partial<HostKeyAnswer> = {}): HostKeyAnswer => ({
  address: '203.0.113.7',
  port: 22,
  hostKey: KEY,
  keyType: 'ssh-ed25519',
  known: '',
  problem: '',
  ...over,
});

describe('the form of a login', () => {
  it('starts as an ISP hands a server over, or with the login that is there and no secret', () => {
    expect(loginFormOf(null)).toEqual({ auth: 'Password', user: 'root', port: '22', password: '', sshPrivateKey: '' });
    expect(loginFormOf({ auth: 'Key', user: 'admin', port: 2222, hostKey: KEY })).toEqual({
      auth: 'Key',
      user: 'admin',
      port: '2222',
      password: '',
      sshPrivateKey: '',
    });
  });

  it('knows a port', () => {
    expect(['1', ' 22 ', '65535'].map(portOf)).toEqual([1, 22, 65535]);
    expect(['', '0', '65536', '22a', '-1', '2.2', '1e3', '000022'].map(portOf)).toEqual(Array(8).fill(null));
  });

  it('names every problem at its field, and only of the way that is chosen', () => {
    expect(checkLoginForm(form())).toEqual({});
    expect(checkLoginForm(form({ user: ' ', port: '', password: '' }))).toEqual({
      user: 'enter the user to log in as',
      port: 'must be between 1 and 65535',
      password: 'enter the password',
    });
    expect(checkLoginForm(form({ user: 'ro ot' })).user).toBe('is not a login name');
    expect(checkLoginForm(form({ user: 'ro\u0007ot' })).user).toBe('is not a login name');
    expect(checkLoginForm(form({ user: 'u'.repeat(64) })).user).toBeUndefined();
    expect(checkLoginForm(form({ user: 'u'.repeat(65) })).user).toBe('must be at most 64 characters');
    expect(checkLoginForm(form({ auth: 'Key', password: '' }))).toEqual({ sshPrivateKey: 'paste a private key' });
    expect(checkLoginForm(form({ auth: 'Key', sshPrivateKey: 'example' }))).toEqual({
      sshPrivateKey: 'is not a private key in OpenSSH or PEM form',
    });
    expect(checkLoginForm(form({ auth: 'AccountKey', password: '' }))).toEqual({});
  });

  it('sends the secret of the chosen way only, and a password as it was typed', () => {
    const both = form({ user: ' root ', port: ' 2222 ', password: ' example ', sshPrivateKey: '\nPRIVATE KEY\n\n' });
    expect(loginInput(both, KEY)).toEqual({ auth: 'Password', user: 'root', port: 2222, password: ' example ', hostKey: KEY });
    expect(loginInput({ ...both, auth: 'Key' }, '')).toEqual({ auth: 'Key', user: 'root', port: 2222, sshPrivateKey: 'PRIVATE KEY\n' });
    expect(loginInput({ ...both, auth: 'AccountKey' }, KEY)).toEqual({ auth: 'AccountKey', user: 'root', port: 2222, hostKey: KEY });
  });
});

describe('what the host key means', () => {
  it('tells a new key, the known one and another apart', () => {
    expect(keyViewOf(answer()).state).toBe('new');
    expect(keyViewOf(answer({ known: KEY })).state).toBe('known');
    expect(keyViewOf(answer({ known: OTHER }))).toEqual({ state: 'changed', hostKey: KEY, keyType: 'ssh-ed25519', known: OTHER });
    // A server that shows none is no server with another key.
    expect(keyViewOf(answer({ hostKey: '', known: OTHER, problem: 'the server refuses connections on port 22' }))).toEqual({
      state: 'unread',
      problem: 'the server refuses connections on port 22',
    });
    expect(keyViewOf(answer({ hostKey: '' }))).toEqual({ state: 'unread', problem: 'the server did not show one' });
  });

  const views: Record<KeyView['state'], KeyView> = {
    reading: { state: 'reading' },
    unread: { state: 'unread', problem: 'x' },
    new: { state: 'new', hostKey: KEY, keyType: '', known: '' },
    known: { state: 'known', hostKey: KEY, keyType: '', known: KEY },
    changed: { state: 'changed', hostKey: KEY, keyType: '', known: OTHER },
  };

  // The label says what happens: whoever only stores the login reads no "log in".
  it.each<[KeyView['state'], string, string, boolean]>([
    ['reading', 'Save and log in', 'Save', true],
    ['unread', 'Save and log in', 'Save', true],
    ['new', 'Trust this key and log in', 'Trust this key and save', false],
    ['known', 'Save and log in', 'Save', false],
    ['changed', 'Trust this key and log in', 'Trust this key and save', true],
  ])('says on the button what it does, for a password and a key that is %s', (state, operator, editor, off) => {
    expect(saveButton(views[state], 'Password', false, true)).toMatchObject({ label: operator, off, logsIn: true });
    expect(saveButton(views[state], 'Password', false, false)).toMatchObject({ label: editor, off, logsIn: false });
  });

  it('lets a key that is ticked through, and a login without a password where none was read', () => {
    expect(saveButton(views.changed, 'Password', true, true).off).toBe(false);
    for (const auth of ['Key', 'AccountKey'] as const) {
      expect(saveButton(views.unread, auth, false, true)).toEqual({ label: 'Save', off: false, logsIn: false });
    }
    expect(saveButton(views.unread, 'Password', true, true).reason).toBe("A password needs the server's host key");
  });
});
