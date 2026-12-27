// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest';
import type { HostLogin } from '../api/types';
import { KEY_A, KEY_B, sshOf } from '../test/mockTerminal';
import { changedLoginText, hasTerminal, readLogin, sshCommand, terminalPath, terminalReason } from './ssh';

const login: HostLogin = { auth: 'Password', user: 'admin', port: 2222, hostKey: KEY_A };

describe('the ssh command of a host', () => {
  it.each([
    [{}, 'ssh root@192.0.2.78'],
    [{ port: 2222 }, 'ssh -p 2222 root@192.0.2.78'],
    [{ user: '_svc.meshi-1' }, 'ssh _svc.meshi-1@192.0.2.78'],
  ])('is what a shell takes: %j', (over, command) => {
    expect(sshCommand(sshOf(over))).toBe(command);
  });

  it.each(['-oProxyCommand=id', 'a b', 'a;id', '$(id)', '`id`', "a'b", 'a@b', 'jürgen', 'a\nb', 'a\\b', ''])('is none for the user name %j', (user) => {
    expect(sshCommand(sshOf({ user }))).toBeNull();
  });

  it('is none without an IPv4 address', () => {
    expect(sshCommand(sshOf({ address: '' }))).toBeNull();
    expect(sshCommand(sshOf({ address: '2001:db8::1' }))).toBeNull();
  });
});

describe('why no terminal can open', () => {
  const host = { ssh: sshOf(), login: null, phase: 'Available' } as const;

  it('is nothing where one can, and where the page itself says it', () => {
    expect(terminalReason(host, true)).toBeNull();
    expect(terminalReason({ ...host, ssh: sshOf({ terminalProblem: 'no-ssh', terminalMessage: 'The server refuses SSH.' }) }, true)).toBeNull();
  });

  it.each(['operation', 'half-written', 'no-ipv4'] as const)("is meshi's sentence: %s", (terminalProblem) => {
    expect(terminalReason({ ...host, ssh: sshOf({ terminalProblem, terminalMessage: 'Something is in the way.' }) }, true)).toBe('Something is in the way.');
    expect(terminalReason({ ...host, ssh: sshOf({ terminalProblem }) }, true)).toBe('No terminal can open on this server now.');
  });

  it('is what to do where there is nothing to log in with', () => {
    const none = { ...host, ssh: sshOf({ terminalProblem: 'no-login', terminalMessage: 'x' }) };
    expect(terminalReason(none, true)).toMatch(/^The account has no .* Set a login for this server/);
    expect(terminalReason(none, false)).toMatch(/^The account has no .*[^x]$/);
  });

  // The sentences are those of internal/sshlogin/shell.go.
  it.each([
    ['rescue', 'the rescue system that the server waits in'],
    ['installed', 'the system that meshi installed'],
  ] as const)('is the key that the account has not, for a system that lets in nothing else: %s', (whose, system) => {
    const terminalMessage = `meshi has nothing to log in with: ${system} lets in the account's key only, and the account has none.`;
    const none = { ...host, ssh: sshOf({ whose, terminalProblem: 'no-login', terminalMessage }) };
    expect(terminalReason(none, true)).toBe(`${terminalMessage} Add an SSH key in the account's settings.`);
  });

  it('is there for a host with the answer of an older meshi or in the archive', () => {
    expect(hasTerminal(host)).toBe(true);
    expect(hasTerminal({ ...host, phase: 'Archived' })).toBe(false);
    expect(hasTerminal({ phase: 'Available' } as never)).toBe(false);
  });

  it('has a page of its own', () => {
    expect(terminalPath({ namespace: 'default', name: 'robot-main-1' })).toBe('/hosts/default/robot-main-1/terminal');
  });
});

describe('a login that changed', () => {
  it('is said with what it was, until somebody confirmed the new one', () => {
    expect(changedLoginText(sshOf())).toBe('');
    expect(changedLoginText(sshOf({ lookedAt: false }))).toBe('');
    const was = `root 22 ${KEY_A}`;
    const now = { ...login, lookedAt: false, confirmedLogin: was };
    expect(changedLoginText(sshOf(now))).toBe('The login of this host has changed since the last terminal: it was root, port 22.');
    expect(changedLoginText(sshOf({ ...now, lookedAt: true }))).toBe('');
  });

  it('says another host key, and what it means', () => {
    const text = changedLoginText(sshOf({ hostKey: KEY_B, lookedAt: false, confirmedLogin: `root 22 ${KEY_A}` }));
    expect(text).toContain(`it was ${KEY_A}`);
    expect(text).toContain('somebody may be in between');
  });

  it('says nothing of the rescue system, whose key is another one each time, and nothing for an older meshi', () => {
    expect(changedLoginText(sshOf({ whose: 'rescue', hostKey: KEY_B, lookedAt: false, confirmedLogin: `root 22 ${KEY_A}` }))).toBe('');
    const { confirmedLogin: _, ...older } = sshOf({ lookedAt: false });
    expect(changedLoginText(older)).toBe('');
  });

  it('is read from its text', () => {
    expect(readLogin(`root 22 ${KEY_A}`)).toEqual({ user: 'root', port: '22', hostKey: KEY_A });
    expect(readLogin('')).toBeNull();
    expect(readLogin('root 22')).toBeNull();
  });
});
